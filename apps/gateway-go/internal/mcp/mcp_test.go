package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
)

func newTestMCPServer() *Server {
	s := NewServer(ServerInfo{Name: "FactoryBridge-Test", Version: "1.0.0-test"}, "Test instructions")
	s.RegisterTool(ToolDef{
		Spec: ToolSpec{
			Name:        "read_ping",
			Description: "Read-only ping",
			Annotations: &ToolAnnotations{ReadOnlyHint: BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, caller Caller, _ json.RawMessage) (ToolCallResult, error) {
			return JSONResult(map[string]any{"actor": caller.Username, "ok": true}), nil
		},
	})
	s.RegisterTool(ToolDef{
		Spec: ToolSpec{
			Name:        "eng_diag",
			Description: "Engineer diagnostic",
			Annotations: &ToolAnnotations{ReadOnlyHint: BoolPtr(true)},
		},
		MinRole: auth.RoleEngineer,
		Handler: func(_ context.Context, _ Caller, _ json.RawMessage) (ToolCallResult, error) {
			return TextResult("diag-ok"), nil
		},
	})
	s.RegisterTool(ToolDef{
		Spec: ToolSpec{
			Name:        "write_value",
			Description: "Controlled write",
			Annotations: &ToolAnnotations{ReadOnlyHint: BoolPtr(false), DestructiveHint: BoolPtr(true)},
		},
		MinRole: auth.RoleOperator,
		IsWrite: true,
		Handler: func(_ context.Context, _ Caller, _ json.RawMessage) (ToolCallResult, error) {
			return JSONResult(map[string]any{"written": true}), nil
		},
	})
	s.RegisterResource(ResourceDef{
		Spec:    ResourceSpec{URI: "factorybridge://overview", Name: "Overview", MimeType: "application/json"},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ Caller, uri string) (ResourceContent, error) {
			return ResourceContent{URI: uri, MimeType: "application/json", Text: `{"status":"ok"}`}, nil
		},
	})
	s.RegisterResourceTemplate(ResourceTemplateDef{
		Spec: ResourceTemplateSpec{
			URITemplate: "factorybridge://channels/{channelId}/snapshot",
			Name:        "Channel Snapshot",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Match: func(uri string) (string, bool) {
			const prefix = "factorybridge://channels/"
			const suffix = "/snapshot"
			if strings.HasPrefix(uri, prefix) && strings.HasSuffix(uri, suffix) {
				id := strings.TrimSuffix(strings.TrimPrefix(uri, prefix), suffix)
				if id != "" && !strings.Contains(id, "/") {
					return id, true
				}
			}
			return "", false
		},
		Handler: func(_ context.Context, _ Caller, uri, channelID string) (ResourceContent, error) {
			return ResourceContent{URI: uri, MimeType: "application/json", Text: `{"channelId":"` + channelID + `"}`}, nil
		},
	})
	s.RegisterPrompt(PromptDef{
		Spec: PromptSpec{
			Name:        "diagnose",
			Description: "Diagnose a channel",
			Arguments:   []PromptArgument{{Name: "channelId", Required: true}},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ Caller, args map[string]string) (PromptResult, error) {
			return PromptResult{
				Description: "Diagnose " + args["channelId"],
				Messages: []PromptMessage{
					{Role: "user", Content: ContentItem{Type: "text", Text: "Inspect " + args["channelId"]}},
				},
			}, nil
		},
	})
	return s
}

func TestProtocolLifecycleAndRBACFiltering(t *testing.T) {
	srv := newTestMCPServer()
	viewer := Caller{Username: "agent:readonly", Role: auth.RoleViewer, AllowWriteTools: false}
	operatorWrite := Caller{Username: "agent:ctrl", Role: auth.RoleOperator, AllowWriteTools: true}
	engineerReadOnly := Caller{Username: "eng", Role: auth.RoleEngineer, AllowWriteTools: false}

	// 1. Initialize via HTTP sets Mcp-Session-Id and MCP-Protocol-Version.
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req, viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize status=%d body=%s", rec.Code, rec.Body.String())
	}
	sid := rec.Header().Get(HeaderSessionID)
	if !strings.HasPrefix(sid, "mcp_") {
		t.Fatalf("expected Mcp-Session-Id header, got %q", sid)
	}
	if got := rec.Header().Get(HeaderProtocolVersion); got != ProtocolVersion {
		t.Fatalf("expected protocol version %q, got %q", ProtocolVersion, got)
	}

	// 2. Notification returns 202 Accepted with empty body.
	notifReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	notifReq.Header.Set(HeaderSessionID, sid)
	notifRec := httptest.NewRecorder()
	srv.ServeHTTP(notifRec, notifReq, viewer)
	if notifRec.Code != http.StatusAccepted || notifRec.Body.Len() != 0 {
		t.Fatalf("expected 202 empty body for notification, got %d %q", notifRec.Code, notifRec.Body.String())
	}

	// 3. tools/list dynamically filters by role & AllowWriteTools.
	listTools := func(c Caller) []string {
		b, _, _ := srv.HandlePayload(context.Background(), c, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
		var resp struct {
			Result struct {
				Tools []ToolSpec `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatalf("unmarshal tools/list: %v", err)
		}
		names := make([]string, 0, len(resp.Result.Tools))
		for _, tool := range resp.Result.Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	if got := strings.Join(listTools(viewer), ","); got != "read_ping" {
		t.Fatalf("viewer tools = %q, want read_ping", got)
	}
	if got := strings.Join(listTools(engineerReadOnly), ","); got != "read_ping,eng_diag" {
		t.Fatalf("engineer read-only tools = %q, want read_ping,eng_diag", got)
	}
	if got := strings.Join(listTools(operatorWrite), ","); got != "read_ping,write_value" {
		t.Fatalf("operator write tools = %q, want read_ping,write_value", got)
	}

	// 4. Direct tools/call on forbidden or disabled write tool is hard-rejected (-32003).
	b, _, _ := srv.HandlePayload(context.Background(), engineerReadOnly, []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_value"}}`))
	var errResp Response
	_ = json.Unmarshal(b, &errResp)
	if errResp.Error == nil || errResp.Error.Code != CodeForbidden {
		t.Fatalf("expected forbidden error for write_value when AllowWriteTools=false, got %s", string(b))
	}

	b, _, _ = srv.HandlePayload(context.Background(), viewer, []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"eng_diag"}}`))
	errResp = Response{}
	_ = json.Unmarshal(b, &errResp)
	if errResp.Error == nil || errResp.Error.Code != CodeForbidden {
		t.Fatalf("expected forbidden error for viewer calling eng_diag, got %s", string(b))
	}

	// 5. Resources static + template read.
	b, _, _ = srv.HandlePayload(context.Background(), viewer, []byte(`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"factorybridge://channels/ch-9/snapshot"}}`))
	if !strings.Contains(string(b), `"channelId":"ch-9"`) && !strings.Contains(string(b), `\"channelId\":\"ch-9\"`) {
		t.Fatalf("expected channel snapshot content, got %s", string(b))
	}

	// 6. Prompts missing required argument -> -32602.
	b, _, _ = srv.HandlePayload(context.Background(), viewer, []byte(`{"jsonrpc":"2.0","id":6,"method":"prompts/get","params":{"name":"diagnose","arguments":{}}}`))
	errResp = Response{}
	_ = json.Unmarshal(b, &errResp)
	if errResp.Error == nil || errResp.Error.Code != CodeInvalidParams {
		t.Fatalf("expected -32602 for missing required prompt arg, got %s", string(b))
	}

	// 7. Unknown method -> -32601, bad JSON -> -32700.
	b, _, _ = srv.HandlePayload(context.Background(), viewer, []byte(`{"jsonrpc":"2.0","id":7,"method":"unknown/foo"}`))
	errResp = Response{}
	_ = json.Unmarshal(b, &errResp)
	if errResp.Error == nil || errResp.Error.Code != CodeMethodNotFound {
		t.Fatalf("expected -32601, got %s", string(b))
	}
	b, _, _ = srv.HandlePayload(context.Background(), viewer, []byte(`{bad json`))
	errResp = Response{}
	_ = json.Unmarshal(b, &errResp)
	if errResp.Error == nil || errResp.Error.Code != CodeParseError {
		t.Fatalf("expected -32700, got %s", string(b))
	}

	// 8. GET returns 405 Method Not Allowed, DELETE returns 204 and clears session.
	getReq := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq, viewer)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status=%d, want 405", getRec.Code)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	delReq.Header.Set(HeaderSessionID, sid)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq, viewer)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /mcp status=%d, want 204", delRec.Code)
	}
	if srv.DeleteSession(sid) {
		t.Fatalf("expected session %q to already be deleted", sid)
	}

	// 9. SSE-only Accept framing works for clients expecting text/event-stream.
	sseReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":8,"method":"ping"}`))
	sseReq.Header.Set("Accept", "text/event-stream")
	sseRec := httptest.NewRecorder()
	srv.ServeHTTP(sseRec, sseReq, viewer)
	if sseRec.Code != http.StatusOK || !strings.HasPrefix(sseRec.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(sseRec.Body.String(), "event: message\ndata: ") {
		t.Fatalf("expected SSE formatted response, got code=%d ct=%q body=%q", sseRec.Code, sseRec.Header().Get("Content-Type"), sseRec.Body.String())
	}
}
