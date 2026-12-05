package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/api"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
)

func TestMCPStdioBridgeEndToEnd(t *testing.T) {
	ctx := context.Background()
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(ctx) }()

	server := api.NewServerWithOptions(config.Config{}, engine, api.SecurityOptions{
		ViewerToken: "tok-bridge-viewer",
	})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	inputLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"test-cli","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_gateway_health","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	err := runMCPStdioBridge(ctx, strings.NewReader(inputLines), &stdout, &stderr, mcpBridgeOptions{
		URL:     ts.URL + "/mcp",
		Token:   "tok-bridge-viewer",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("runMCPStdioBridge error: %v (stderr=%s)", err, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC response lines (notification produces 0), got %d:\n%s", len(lines), stdout.String())
	}

	for i, line := range lines {
		var resp mcp.Response
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("line %d invalid JSON-RPC: %v (%s)", i, err, line)
		}
		if resp.JSONRPC != "2.0" || resp.Error != nil {
			t.Fatalf("line %d unexpected error: %s", i, line)
		}
	}
	if !strings.Contains(lines[0], "FactoryBridge Industrial Gateway") {
		t.Fatalf("initialize response missing serverInfo: %s", lines[0])
	}
	if !strings.Contains(lines[1], "get_gateway_health") {
		t.Fatalf("tools/list response missing get_gateway_health: %s", lines[1])
	}
	if !strings.Contains(lines[2], "uptimeSec") {
		t.Fatalf("get_gateway_health tool response missing uptimeSec: %s", lines[2])
	}
}

func TestMCPStdioBridgeAuthFailureEmitsJSONRPCError(t *testing.T) {
	ctx := context.Background()
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(ctx) }()

	server := api.NewServerWithOptions(config.Config{}, engine, api.SecurityOptions{
		ViewerToken: "correct-token",
	})
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runMCPStdioBridge(ctx, strings.NewReader(`{"jsonrpc":"2.0","id":99,"method":"ping"}`+"\n"), &stdout, &stderr, mcpBridgeOptions{
		URL:     ts.URL + "/mcp",
		Token:   "wrong-token",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("unexpected bridge error: %v", err)
	}
	var resp mcp.Response
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil {
		t.Fatalf("expected valid JSON-RPC error line on stdout, got %q", stdout.String())
	}
	if resp.Error == nil || resp.Error.Code != mcp.CodeUnauthorized {
		t.Fatalf("expected CodeUnauthorized (%d), got %+v", mcp.CodeUnauthorized, resp.Error)
	}
	if !strings.Contains(stderr.String(), "HTTP 401") {
		t.Fatalf("expected HTTP 401 diagnostic on stderr, got %q", stderr.String())
	}
}

func TestCmdMCPHelpAndUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("help exit=%d", code)
	}
	if !strings.Contains(stdout.String(), "mcp") {
		t.Fatalf("help output missing mcp subcommand: %s", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"mcp", "--url", "ftp://invalid"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("expected exitUsage for invalid --url, got %d", code)
	}
}
