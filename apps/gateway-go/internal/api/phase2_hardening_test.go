package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestPhase2PrometheusMetricsAndOpenAPISchemas(t *testing.T) {
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels: []domain.Channel{
			{ID: "ch-1", Name: "LineA_PLC", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: 502, Enabled: true, PollIntervalMs: 1000},
		},
		Tags: []domain.Tag{
			{ID: "t-1", ChannelID: "ch-1", Name: "Temp", Address: "40001", DataType: "Float"},
		},
		Raw: map[string]any{},
	}
	engine := acquisition.NewEngine(engineChannels(cfg), engineTags(cfg), nil)
	server := NewServerWithOptions(cfg, engine, SecurityOptions{AdminToken: "adm-tok", OperatorToken: "op-tok", ViewerToken: "vw-tok"})
	defer server.Close()
	handler := server.Handler()

	// Verify enriched Prometheus metrics
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer vw-tok")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, metric := range []string{
		"factorybridge_process_uptime_seconds",
		`factorybridge_channel_up{channel_id="ch-1",name="LineA_PLC",protocol="Modbus TCP"}`,
		"factorybridge_channel_samples_total",
		"factorybridge_channel_errors_total",
		"factorybridge_channel_avg_cycle_ms",
		"factorybridge_db_batch_pending",
		"factorybridge_db_batch_isolated_total",
		"factorybridge_northbound_connected",
		"factorybridge_websocket_clients",
		"factorybridge_go_goroutines",
		"factorybridge_go_mem_alloc_bytes",
	} {
		if !strings.Contains(body, metric) {
			t.Errorf("missing prometheus metric %q", metric)
		}
	}

	// Verify OpenAPI schemas & instance-scoped routes
	req2 := httptest.NewRequest(http.MethodGet, "/api/system/openapi.json", nil)
	req2.Header.Set("Authorization", "Bearer op-tok")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/system/openapi.json: %d", rec2.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode openapi: %v", err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"Error", "Channel", "Tag", "AlarmRule", "Recipe", "ScriptConfig", "StorageTask", "ConfigVersion"} {
		if _, ok := schemas[name]; !ok {
			t.Errorf("openapi missing schema %s", name)
		}
	}
}

func TestPhase2ScriptTagExtractionAndHotIntervalReconfigure(t *testing.T) {
	// Build 150 tags so selective extraction activates (> 100 tags).
	channels := []domain.Channel{{ID: "c1", Name: "PLC1"}}
	tags := make([]domain.Tag, 0, 150)
	for i := 0; i < 150; i++ {
		tags = append(tags, domain.Tag{
			ID:        fmt.Sprintf("tag-%d", i),
			ChannelID: "c1",
			Name:      fmt.Sprintf("V%d", i),
		})
	}

	// Static literal Read/Write extracts only referenced tags.
	selected, _ := selectScriptTags(tags, channels, `const a = Read('V3'); Write("PLC1.V42", a + 1);`, "tag-7")
	if len(selected) != 3 {
		t.Fatalf("expected 3 selected tags (V3, V42, tag-7), got %d", len(selected))
	}

	// Dynamic key falls back to passing all tags safely.
	selectedDyn, _ := selectScriptTags(tags, channels, `const k = 'V1'; Read(k);`, "")
	if len(selectedDyn) != 150 {
		t.Fatalf("expected all 150 tags for dynamic Read(k), got %d", len(selectedDyn))
	}

	// Hot interval reconfiguration restarts ticker when intervalMs changes.
	cfg := config.Config{
		Raw: map[string]any{
			"scripts": []any{
				map[string]any{
					"id": "scr_1", "name": "Periodic", "code": "log('hi')", "enabled": true,
					"trigger": map[string]any{"type": "interval", "intervalMs": 5000},
				},
			},
		},
	}
	server := NewServerWithOptions(cfg, acquisition.NewEngine(nil, nil, nil), SecurityOptions{})
	defer server.Close()

	server.scriptEngine.mu.Lock()
	firstInterval := server.scriptEngine.timers["scr_1"].intervalMs
	server.scriptEngine.mu.Unlock()
	if firstInterval != 5000 {
		t.Fatalf("expected initial interval 5000, got %d", firstInterval)
	}

	// Update intervalMs to 1500 and reconfigure.
	server.configMu.Lock()
	_ = server.commitRawLocked("scripts", []any{
		map[string]any{
			"id": "scr_1", "name": "Periodic", "code": "log('hi')", "enabled": true,
			"trigger": map[string]any{"type": "interval", "intervalMs": 1500},
		},
	})
	server.configMu.Unlock()
	server.scriptEngine.configure()

	server.scriptEngine.mu.Lock()
	updatedInterval := server.scriptEngine.timers["scr_1"].intervalMs
	server.scriptEngine.mu.Unlock()
	if updatedInterval != 1500 {
		t.Fatalf("expected hot-updated interval 1500, got %d", updatedInterval)
	}
}
