package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
)

type mcpBridgeOptions struct {
	URL      string
	Token    string
	Insecure bool
	Timeout  time.Duration
}

func cmdMCP(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	defaultURL := strings.TrimSpace(os.Getenv("FB_MCP_URL"))
	if defaultURL == "" {
		defaultURL = "http://127.0.0.1:18080/mcp"
	}
	targetURL := fs.String("url", defaultURL, "网关 Streamable HTTP MCP 端点 URL；环境变量 FB_MCP_URL")
	token := fs.String("token", strings.TrimSpace(os.Getenv("FB_MCP_TOKEN")), "Bearer Token 或 Agent API Key（fbk_...）；环境变量 FB_MCP_TOKEN")
	insecure := fs.Bool("insecure", parseBool(os.Getenv("FB_MCP_INSECURE"), false), "跳过 HTTPS 自签名证书校验（仅限受信任局域网）；环境变量 FB_MCP_INSECURE")
	timeoutSec := fs.Int("timeout", 30, "单次 MCP 请求超时时间（秒）")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	u := strings.TrimSpace(*targetURL)
	if u == "" {
		fmt.Fprintln(stderr, "mcp: --url 不能为空")
		return exitUsage
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		fmt.Fprintln(stderr, "mcp: --url 必须以 http:// 或 https:// 开头")
		return exitUsage
	}
	if *timeoutSec < 1 {
		*timeoutSec = 30
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := runMCPStdioBridge(ctx, os.Stdin, stdout, stderr, mcpBridgeOptions{
		URL:      u,
		Token:    strings.TrimSpace(*token),
		Insecure: *insecure,
		Timeout:  time.Duration(*timeoutSec) * time.Second,
	})
	if err != nil {
		fmt.Fprintf(stderr, "mcp bridge error: %v\n", err)
		return exitError
	}
	return exitOK
}

// runMCPStdioBridge forwards newline-delimited JSON-RPC 2.0 messages between stdin/stdout
// and a running Factory Bridge gateway's Streamable HTTP /mcp endpoint.
// All diagnostics are strictly written to stderr so stdout remains valid JSON-RPC.
func runMCPStdioBridge(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, opts mcpBridgeOptions) error {
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if opts.Insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // Explicit --insecure opt-in for LAN self-signed gateway certs
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   opts.Timeout,
	}

	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var sessionID string
	defer func() {
		if sessionID == "" {
			return
		}
		delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, opts.URL, nil)
		if err != nil {
			return
		}
		req.Header.Set(mcp.HeaderSessionID, sessionID)
		if opts.Token != "" {
			req.Header.Set("Authorization", "Bearer "+opts.Token)
		}
		if resp, err := client.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		reqCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, opts.URL, bytes.NewReader(line))
		if err != nil {
			cancel()
			writeStdioBridgeError(stdout, line, mcp.CodeInternalError, "build request: "+err.Error())
			continue
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "application/json, text/event-stream")
		httpReq.Header.Set(mcp.HeaderProtocolVersion, mcp.ProtocolVersion)
		if opts.Token != "" {
			httpReq.Header.Set("Authorization", "Bearer "+opts.Token)
		}
		if sessionID != "" {
			httpReq.Header.Set(mcp.HeaderSessionID, sessionID)
		}

		resp, err := client.Do(httpReq)
		if err != nil {
			cancel()
			fmt.Fprintf(stderr, "mcp bridge post failed: %v\n", err)
			writeStdioBridgeError(stdout, line, mcp.CodeInternalError, "gateway unreachable: "+err.Error())
			continue
		}

		if sid := strings.TrimSpace(resp.Header.Get(mcp.HeaderSessionID)); sid != "" {
			sessionID = sid
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil {
			writeStdioBridgeError(stdout, line, mcp.CodeInternalError, "read response: "+readErr.Error())
			continue
		}

		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			continue
		}

		if resp.StatusCode >= 400 {
			trimmed := bytes.TrimSpace(body)
			// If server already returned a JSON-RPC error object with matching structure, forward it.
			var rpcCheck struct {
				JSONRPC string `json:"jsonrpc"`
			}
			if json.Unmarshal(trimmed, &rpcCheck) == nil && rpcCheck.JSONRPC == "2.0" {
				if err := writeCompactJSONLine(stdout, trimmed); err != nil {
					return err
				}
				continue
			}
			code := mcp.CodeInternalError
			if resp.StatusCode == http.StatusUnauthorized {
				code = mcp.CodeUnauthorized
			} else if resp.StatusCode == http.StatusForbidden {
				code = mcp.CodeForbidden
			}
			msg := fmt.Sprintf("HTTP %d from %s: %s", resp.StatusCode, opts.URL, strings.TrimSpace(string(trimmed)))
			fmt.Fprintln(stderr, msg)
			writeStdioBridgeError(stdout, line, code, msg)
			continue
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "text/event-stream") {
			sseScanner := bufio.NewScanner(bytes.NewReader(body))
			for sseScanner.Scan() {
				sline := strings.TrimSpace(sseScanner.Text())
				if strings.HasPrefix(sline, "data:") {
					payload := bytes.TrimSpace([]byte(strings.TrimPrefix(sline, "data:")))
					if len(payload) > 0 {
						if err := writeCompactJSONLine(stdout, payload); err != nil {
							return err
						}
					}
				}
			}
			continue
		}

		if len(bytes.TrimSpace(body)) > 0 {
			if err := writeCompactJSONLine(stdout, body); err != nil {
				return err
			}
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

func writeCompactJSONLine(w io.Writer, raw []byte) error {
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, bytes.TrimSpace(raw)); err != nil {
		// Fall back to single-line sanitized output if not strictly compactable.
		clean := bytes.ReplaceAll(bytes.TrimSpace(raw), []byte("\n"), []byte(" "))
		clean = bytes.ReplaceAll(clean, []byte("\r"), []byte(""))
		_, writeErr := fmt.Fprintf(w, "%s\n", clean)
		return writeErr
	}
	compacted.WriteByte('\n')
	_, err := w.Write(compacted.Bytes())
	return err
}

func writeStdioBridgeError(stdout io.Writer, reqLine []byte, code int, message string) {
	var incoming struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(reqLine, &incoming)
	// Notifications have no id; do not fabricate a response for them.
	if len(incoming.ID) == 0 {
		return
	}
	resp := mcp.Response{
		JSONRPC: "2.0",
		ID:      incoming.ID,
		Error:   mcp.NewRPCError(code, message),
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = stdout.Write(append(encoded, '\n'))
}
