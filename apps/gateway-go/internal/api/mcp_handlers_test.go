package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/audit"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
)

func postMCP(t *testing.T, handler http.Handler, token, sessionID string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal rpc payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set(mcp.HeaderSessionID, sessionID)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMCPAgentAPIKeysLifecycleAndSecurity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	stateDB, err := db.OpenPath(ctx, filepath.Join(tmpDir, "gateway.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = stateDB.Close() }()
	batch := db.NewBatch(stateDB)

	auditLog := audit.NewDB(stateDB, "")
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(ctx) }()

	server := NewServerWithOptions(config.Config{}, engine, SecurityOptions{
		AdminToken: "tok-admin",
		StateDB:    stateDB,
		State:      batch,
		Audit:      auditLog,
	})
	handler := server.Handler()

	// 1. Creating an admin-role Agent API Key must be rejected (400).
	reqAdminKey := httptest.NewRequest(http.MethodPost, "/api/mcp/keys", strings.NewReader(`{"name":"bad-admin","role":"admin"}`))
	reqAdminKey.Header.Set("Content-Type", "application/json")
	reqAdminKey.Header.Set("Authorization", "Bearer tok-admin")
	recAdminKey := httptest.NewRecorder()
	handler.ServeHTTP(recAdminKey, reqAdminKey)
	if recAdminKey.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting admin role agent key, got %d: %s", recAdminKey.Code, recAdminKey.Body.String())
	}

	// 2. Create a viewer Agent API Key.
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/mcp/keys", strings.NewReader(`{"name":"claude-viewer","role":"viewer","expiresInDays":30}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Authorization", "Bearer tok-admin")
	recCreate := httptest.NewRecorder()
	handler.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create key status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		OK           bool        `json:"ok"`
		Key          AgentAPIKey `json:"key"`
		PlaintextKey string      `json:"plaintextKey"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create key: %v", err)
	}
	if !strings.HasPrefix(created.PlaintextKey, "fbk_") || len(created.PlaintextKey) < 20 {
		t.Fatalf("unexpected plaintextKey format: %q", created.PlaintextKey)
	}

	// 3. GET /api/mcp/keys must never leak plaintext or keyHash.
	reqList := httptest.NewRequest(http.MethodGet, "/api/mcp/keys", nil)
	reqList.Header.Set("Authorization", "Bearer tok-admin")
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("list keys status=%d body=%s", recList.Code, recList.Body.String())
	}
	if strings.Contains(recList.Body.String(), created.PlaintextKey) || strings.Contains(recList.Body.String(), "keyHash") {
		t.Fatalf("key listing leaked secret or hash: %s", recList.Body.String())
	}

	// 4. Viewer Agent API Key authenticates on POST /mcp and cannot access admin routes.
	recInit := postMCP(t, handler, created.PlaintextKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": mcp.ProtocolVersion},
	})
	if recInit.Code != http.StatusOK {
		t.Fatalf("mcp initialize with agent key failed: %d %s", recInit.Code, recInit.Body.String())
	}
	sid := recInit.Header().Get(mcp.HeaderSessionID)
	if sid == "" {
		t.Fatalf("missing Mcp-Session-Id header")
	}

	// Viewer key cannot call GET /api/mcp/keys (403).
	reqForbidden := httptest.NewRequest(http.MethodGet, "/api/mcp/keys", nil)
	reqForbidden.Header.Set("Authorization", "Bearer "+created.PlaintextKey)
	recForbidden := httptest.NewRecorder()
	handler.ServeHTTP(recForbidden, reqForbidden)
	if recForbidden.Code != http.StatusForbidden {
		t.Fatalf("viewer agent key should get 403 on /api/mcp/keys, got %d", recForbidden.Code)
	}

	// Viewer key cannot call operator-level get_channel_frames (-32003).
	recFrames := postMCP(t, handler, created.PlaintextKey, sid, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "get_channel_frames", "arguments": map[string]any{"channelId": "ch-1"}},
	})
	if !strings.Contains(recFrames.Body.String(), "-32003") {
		t.Fatalf("expected -32003 forbidden for viewer calling get_channel_frames, got %s", recFrames.Body.String())
	}

	// 5. Key persists across server restarts using the same SQLite DB.
	engine2 := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine2.Stop(ctx) }()
	server2 := NewServerWithOptions(config.Config{}, engine2, SecurityOptions{
		AdminToken: "tok-admin",
		StateDB:    stateDB,
		State:      batch,
	})
	handler2 := server2.Handler()
	recPing := postMCP(t, handler2, created.PlaintextKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "ping",
	})
	if recPing.Code != http.StatusOK {
		t.Fatalf("persisted agent key should authenticate after restart, got %d: %s", recPing.Code, recPing.Body.String())
	}

	// 6. Revoke/delete key and confirm immediate 401 rejection.
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/mcp/keys/"+created.Key.ID, nil)
	reqDel.Header.Set("Authorization", "Bearer tok-admin")
	recDel := httptest.NewRecorder()
	handler2.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("delete key status=%d body=%s", recDel.Code, recDel.Body.String())
	}
	recAfterRevoke := postMCP(t, handler2, created.PlaintextKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "ping",
	})
	if recAfterRevoke.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key should return 401, got %d: %s", recAfterRevoke.Code, recAfterRevoke.Body.String())
	}
}

func TestMCPReadOnlyToolsSecretRedactionAndResources(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	stateDB, err := db.OpenPath(ctx, filepath.Join(tmpDir, "gateway.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = stateDB.Close() }()
	batch := db.NewBatch(stateDB)

	engMin, engMax := 0.0, 100.0
	cfg := config.Config{
		Channels: []domain.Channel{
			{
				ID: "ch-secret", Name: "Boiler PLC", Protocol: "Modbus TCP",
				Host: "127.0.0.1", Port: 502, Enabled: true, PollIntervalMs: 1000,
				Params: map[string]any{
					"driver":   "simulation",
					"password": "super-secret-plc-password",
					"apiKey":   "sk-super-secret-key",
				},
			},
		},
		Tags: []domain.Tag{
			{
				ID: "tag-temp", ChannelID: "ch-secret", Name: "Boiler.Temp",
				Address: "40001", DataType: "Float", Unit: "C", Scale: 1,
				EngMin: &engMin, EngMax: &engMax,
			},
		},
	}

	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(ctx) }()
	server := NewServerWithOptions(cfg, engine, SecurityOptions{
		ViewerToken: "tok-viewer",
		AdminToken:  "tok-admin",
		StateDB:     stateDB,
		State:       batch,
	})
	handler := server.Handler()

	// Seed a history point so query_tag_history returns real stats.
	server.historyStore.add(acquisition.Sample{
		TagID:     "tag-temp",
		Value:     acquisition.NumberValue(42.5),
		Quality:   acquisition.QualityGood,
		SampledAt: time.Now().UnixMilli(),
	})

	// List tools as viewer vs admin (allowWriteTools is false by default).
	recViewerTools := postMCP(t, handler, "tok-viewer", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if recViewerTools.Code != http.StatusOK {
		t.Fatalf("viewer tools/list failed: %d %s", recViewerTools.Code, recViewerTools.Body.String())
	}
	if strings.Contains(recViewerTools.Body.String(), "write_tag_value") || strings.Contains(recViewerTools.Body.String(), "query_database_readonly") {
		t.Fatalf("viewer tools/list exposed privileged/write tools: %s", recViewerTools.Body.String())
	}

	// Admin with default allowWriteTools=false sees all 13 read/diag tools and 0 write tools.
	recAdminTools := postMCP(t, handler, "tok-admin", "", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	var toolsResp struct {
		Result struct {
			Tools []mcp.ToolSpec `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(recAdminTools.Body.Bytes(), &toolsResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(toolsResp.Result.Tools) != 13 {
		t.Fatalf("expected 13 read-only/diag tools when allowWriteTools=false, got %d", len(toolsResp.Result.Tools))
	}

	// Call core read tools and verify zero secret leakage.
	for _, call := range []map[string]any{
		{"name": "get_gateway_health"},
		{"name": "list_channels"},
		{"name": "list_tags", "arguments": map[string]any{"channelId": "ch-secret", "includeLive": true}},
		{"name": "read_live_values", "arguments": map[string]any{"channelId": "ch-secret"}},
		{"name": "query_tag_history", "arguments": map[string]any{"tagIds": []string{"tag-temp"}, "minutes": 60}},
		{"name": "list_alarms"},
		{"name": "get_device_shadow"},
		{"name": "list_databases"},
		{"name": "list_device_templates"},
	} {
		rec := postMCP(t, handler, "tok-viewer", "", map[string]any{
			"jsonrpc": "2.0", "id": 10, "method": "tools/call", "params": call,
		})
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, `"error":`) {
			t.Fatalf("tool %v failed: %d %s", call["name"], rec.Code, body)
		}
		if strings.Contains(body, "super-secret-plc-password") || strings.Contains(body, "sk-super-secret-key") {
			t.Fatalf("tool %v leaked secret material: %s", call["name"], body)
		}
	}

	// Verify read-only SQL guard blocks destructive SQL via query_database_readonly.
	recBadSQL := postMCP(t, handler, "tok-admin", "", map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "tools/call",
		"params": map[string]any{
			"name":      "query_database_readonly",
			"arguments": map[string]any{"sinkId": "local-sqlite", "query": "DROP TABLE history_points"},
		},
	})
	if !strings.Contains(recBadSQL.Body.String(), `"isError":true`) {
		t.Fatalf("expected isError=true blocking DROP TABLE, got %s", recBadSQL.Body.String())
	}

	// Verify valid SELECT executes via query_database_readonly.
	recGoodSQL := postMCP(t, handler, "tok-admin", "", map[string]any{
		"jsonrpc": "2.0", "id": 12, "method": "tools/call",
		"params": map[string]any{
			"name":      "query_database_readonly",
			"arguments": map[string]any{"sinkId": "local-sqlite", "query": "SELECT 1 AS alive"},
		},
	})
	if recGoodSQL.Code != http.StatusOK || strings.Contains(recGoodSQL.Body.String(), `"isError":true`) {
		t.Fatalf("expected valid SELECT to succeed, got %s", recGoodSQL.Body.String())
	}

	// Verify Resources & Resource Template + Secret Redaction.
	recRes := postMCP(t, handler, "tok-viewer", "", map[string]any{
		"jsonrpc": "2.0", "id": 13, "method": "resources/read",
		"params": map[string]any{"uri": "factorybridge://channels/ch-secret/snapshot"},
	})
	if recRes.Code != http.StatusOK || !strings.Contains(recRes.Body.String(), "Boiler.Temp") {
		t.Fatalf("channel snapshot resource failed: %d %s", recRes.Code, recRes.Body.String())
	}
	if strings.Contains(recRes.Body.String(), "super-secret-plc-password") {
		t.Fatalf("channel snapshot resource leaked secret: %s", recRes.Body.String())
	}

	// Verify Prompts.
	recPrompt := postMCP(t, handler, "tok-viewer", "", map[string]any{
		"jsonrpc": "2.0", "id": 14, "method": "prompts/get",
		"params": map[string]any{"name": "diagnose_channel_offline", "arguments": map[string]any{"channelId": "ch-secret"}},
	})
	if recPrompt.Code != http.StatusOK || !strings.Contains(recPrompt.Body.String(), "ch-secret") {
		t.Fatalf("prompts/get failed: %d %s", recPrompt.Code, recPrompt.Body.String())
	}
}

func TestMCPWriteGuardrailsAuditAndWebRouting(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	stateDB, err := db.OpenPath(ctx, filepath.Join(tmpDir, "gateway.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = stateDB.Close() }()
	batch := db.NewBatch(stateDB)
	auditLog := audit.NewDB(stateDB, "")

	// Also mount a static webDir to verify withWeb lets /mcp through!
	webDir := filepath.Join(tmpDir, "web")
	if err := os.MkdirAll(webDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<html>console</html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	engMin, engMax := 0.0, 100.0
	cfg := config.Config{
		Channels: []domain.Channel{
			{
				ID: "ch-sim", Name: "SimPLC", Protocol: "Modbus TCP",
				Host: "127.0.0.1", Port: 502, Enabled: true, PollIntervalMs: 500,
				Params: map[string]any{"driver": "simulation"},
			},
		},
		Tags: []domain.Tag{
			{ID: "tag-allowed", ChannelID: "ch-sim", Name: "Setpoint", Address: "40001", DataType: "Float", Scale: 1, EngMin: &engMin, EngMax: &engMax},
			{ID: "tag-blocked", ChannelID: "ch-sim", Name: "CriticalValve", Address: "40002", DataType: "Float", Scale: 1},
		},
	}

	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	_, _ = engine.Apply(ctx, engineChannels(cfg), engineTags(cfg))
	defer func() { _ = engine.Stop(ctx) }()

	server := NewServerWithOptions(cfg, engine, SecurityOptions{
		OperatorToken: "tok-op",
		AdminToken:    "tok-admin",
		StateDB:       stateDB,
		State:         batch,
		Audit:         auditLog,
		WebDir:        webDir,
		CORSOrigins:   []string{"https://agent.example.com"},
	})
	defer func() {
		if server.closeWeb != nil {
			_ = server.closeWeb()
		}
	}()
	handler := server.Handler()

	// Seed an active alarm for ack_alarm test.
	server.alarms.mu.Lock()
	ev := alarmEvent{ID: "alm_test_1", EventID: "alm_test_1", RuleID: "r1", TagID: "tag-allowed", State: "Active", TS: time.Now().UnixMilli()}
	server.alarms.active["r1"] = ev
	server.alarms.history = append(server.alarms.history, ev)
	server.alarms.mu.Unlock()

	// 1. Verify withWeb passes /mcp through instead of returning index.html.
	recPing := postMCP(t, handler, "tok-op", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if recPing.Code != http.StatusOK || !strings.Contains(recPing.Body.String(), `"jsonrpc":"2.0"`) {
		t.Fatalf("withWeb intercepted /mcp: code=%d body=%s", recPing.Code, recPing.Body.String())
	}

	// 2. Verify CORS preflight exposes Mcp-Session-Id.
	optReq := httptest.NewRequest(http.MethodOptions, "/mcp", nil)
	optReq.Header.Set("Origin", "https://agent.example.com")
	optRec := httptest.NewRecorder()
	handler.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent || !strings.Contains(optRec.Header().Get("Access-Control-Expose-Headers"), mcp.HeaderSessionID) {
		t.Fatalf("CORS preflight failed: code=%d expose=%q", optRec.Code, optRec.Header().Get("Access-Control-Expose-Headers"))
	}

	// 3. Default allowWriteTools=false rejects write_tag_value (-32003).
	recDisabledWrite := postMCP(t, handler, "tok-op", "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "write_tag_value", "arguments": map[string]any{"tagId": "tag-allowed", "value": 50}},
	})
	if !strings.Contains(recDisabledWrite.Body.String(), "-32003") {
		t.Fatalf("expected -32003 when allowWriteTools=false, got %s", recDisabledWrite.Body.String())
	}

	// 4. Enable allowWriteTools with allowlist ["tag-allowed"] and requireEngBounds=true.
	reqCfg := httptest.NewRequest(http.MethodPut, "/api/mcp/config", strings.NewReader(`{
		"enabled": true,
		"allowWriteTools": true,
		"requireEngBounds": true,
		"writableTagIds": ["tag-allowed"]
	}`))
	reqCfg.Header.Set("Content-Type", "application/json")
	reqCfg.Header.Set("Authorization", "Bearer tok-admin")
	recCfg := httptest.NewRecorder()
	handler.ServeHTTP(recCfg, reqCfg)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("update MCP config failed: %d %s", recCfg.Code, recCfg.Body.String())
	}

	// 5. Non-allowlisted tag must be blocked (-32003).
	recBlockedTag := postMCP(t, handler, "tok-op", "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "write_tag_value", "arguments": map[string]any{"tagId": "tag-blocked", "value": 10}},
	})
	if !strings.Contains(recBlockedTag.Body.String(), "-32003") {
		t.Fatalf("expected -32003 for tag not in allowlist, got %s", recBlockedTag.Body.String())
	}

	// 6. Out-of-bounds value (150 > engMax 100) must be blocked (-32602).
	recOOB := postMCP(t, handler, "tok-op", "", map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "write_tag_value", "arguments": map[string]any{"tagId": "tag-allowed", "value": 150}},
	})
	if !strings.Contains(recOOB.Body.String(), "-32602") {
		t.Fatalf("expected -32602 for value exceeding engMax, got %s", recOOB.Body.String())
	}

	// 7. In-bounds value (55) on allowlisted tag succeeds and updates shadow + audit.
	recWriteOK := postMCP(t, handler, "tok-op", "", map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "write_tag_value", "arguments": map[string]any{"tagId": "tag-allowed", "value": 55}},
	})
	if recWriteOK.Code != http.StatusOK || strings.Contains(recWriteOK.Body.String(), `"error":`) || strings.Contains(recWriteOK.Body.String(), `"isError":true`) {
		t.Fatalf("valid write_tag_value failed: %d %s", recWriteOK.Code, recWriteOK.Body.String())
	}

	// 8. ack_alarm succeeds and records mcp: actor.
	recAck := postMCP(t, handler, "tok-op", "", map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": "ack_alarm", "arguments": map[string]any{"eventId": "alm_test_1", "note": "AI triaged"}},
	})
	if recAck.Code != http.StatusOK || !strings.Contains(recAck.Body.String(), "AI triaged") {
		t.Fatalf("ack_alarm failed: %d %s", recAck.Code, recAck.Body.String())
	}

	// 9. apply_device_template creates a channel + tags when called as admin/engineer.
	recApply := postMCP(t, handler, "tok-admin", "", map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{
			"name": "apply_device_template",
			"arguments": map[string]any{
				"templateId":  "tpl_builtin_modbus_meter",
				"mode":        "create_channel",
				"channelName": "MCP-Meter-01",
				"host":        "192.168.10.50",
				"port":        502,
			},
		},
	})
	if recApply.Code != http.StatusOK || !strings.Contains(recApply.Body.String(), "MCP-Meter-01") {
		t.Fatalf("apply_device_template failed: %d %s", recApply.Code, recApply.Body.String())
	}

	// 10. Verify audit log captured mcp: actor entries.
	_ = batch.Flush(ctx)
	events, err := auditLog.Recent(50)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	foundMCPAudit := false
	for _, ev := range events {
		if strings.HasPrefix(ev.Actor, "mcp:") && ev.Action == "mcp.tool.ack_alarm" {
			foundMCPAudit = true
			break
		}
	}
	if !foundMCPAudit {
		t.Fatalf("expected mcp: actor audit entry for mcp.tool.ack_alarm")
	}

	// 11. Disabling MCP returns 503 Service Unavailable.
	reqOff := httptest.NewRequest(http.MethodPut, "/api/mcp/config", strings.NewReader(`{"enabled":false}`))
	reqOff.Header.Set("Content-Type", "application/json")
	reqOff.Header.Set("Authorization", "Bearer tok-admin")
	recOff := httptest.NewRecorder()
	handler.ServeHTTP(recOff, reqOff)
	if recOff.Code != http.StatusOK {
		t.Fatalf("disable MCP failed: %d", recOff.Code)
	}
	recWhenOff := postMCP(t, handler, "tok-op", "", map[string]any{"jsonrpc": "2.0", "id": 8, "method": "ping"})
	if recWhenOff.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when MCP disabled, got %d: %s", recWhenOff.Code, recWhenOff.Body.String())
	}
}

func TestMCPRateLimiting(t *testing.T) {
	ctx := context.Background()
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(ctx) }()
	server := NewServerWithOptions(config.Config{
		Raw: map[string]any{"mcp": map[string]any{"enabled": true, "rateLimitPerMin": float64(3)}},
	}, engine, SecurityOptions{ViewerToken: "tok-v"})
	handler := server.Handler()

	for i := 1; i <= 3; i++ {
		rec := postMCP(t, handler, "tok-v", "", map[string]any{"jsonrpc": "2.0", "id": i, "method": "ping"})
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d expected 200, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	recLimited := postMCP(t, handler, "tok-v", "", map[string]any{"jsonrpc": "2.0", "id": 4, "method": "ping"})
	if recLimited.Code != http.StatusTooManyRequests || recLimited.Header().Get("Retry-After") == "" {
		t.Fatalf("4th call expected 429 with Retry-After, got %d (%s)", recLimited.Code, recLimited.Body.String())
	}
}
