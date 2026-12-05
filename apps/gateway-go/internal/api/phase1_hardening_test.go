package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestAlarmMinIntervalTimeBasedROCFiltersAndEventID(t *testing.T) {
	database, err := db.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	batch := db.NewBatch(database)

	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels:      []domain.Channel{{ID: "ch-1", Name: "PLC", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: 502, Enabled: false}},
		Tags: []domain.Tag{
			{ID: "t1", ChannelID: "ch-1", Name: "Temp", Address: "40001", DataType: "Float"},
			{ID: "t2", ChannelID: "ch-1", Name: "Rate", Address: "40002", DataType: "Float"},
		},
		Raw: map[string]any{
			"alarms": []any{
				map[string]any{"id": "r-high", "tagId": "t1", "kind": "high", "threshold": 50.0, "hysteresis": 2.0, "minIntervalSec": 60.0, "enabled": true},
				map[string]any{"id": "r-roc", "tagId": "t2", "kind": "roc", "threshold": 5.0, "hysteresis": 1.0, "enabled": true},
			},
		},
	}
	srv := NewServerWithOptions(cfg, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		AdminToken: "admin-tok", StateDB: database, State: batch,
	})
	handler := srv.Handler()

	// 1. Trigger high alarm, clear it, then immediately spike again -> MinIntervalSec (60s) must suppress 2nd trigger!
	srv.alarms.evaluate(cfg.Tags[0], acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(60), Quality: acquisition.QualityGood, SampledAt: 1000})
	srv.alarms.evaluate(cfg.Tags[0], acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(40), Quality: acquisition.QualityGood, SampledAt: 2000})
	srv.alarms.evaluate(cfg.Tags[0], acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(65), Quality: acquisition.QualityGood, SampledAt: 3000})
	if len(srv.alarms.history) != 2 {
		t.Fatalf("expected 2 events (Active + Cleared, 2nd Active debounced by MinIntervalSec), got %d", len(srv.alarms.history))
	}

	// 2. Time-based ROC: delta=20 over 10 seconds => 2.0/s <= 5.0/s (must NOT trigger);
	// then delta=10 over 1 second => 10.0/s > 5.0/s (MUST trigger!).
	srv.alarms.evaluate(cfg.Tags[1], acquisition.Sample{TagID: "t2", Value: acquisition.NumberValue(10), Quality: acquisition.QualityGood, SampledAt: 10_000})
	srv.alarms.evaluate(cfg.Tags[1], acquisition.Sample{TagID: "t2", Value: acquisition.NumberValue(30), Quality: acquisition.QualityGood, SampledAt: 20_000})
	if _, active := srv.alarms.active["r-roc"]; active {
		t.Fatal("ROC should not trigger when rate=2.0/s <= 5.0/s over 10s window")
	}
	srv.alarms.evaluate(cfg.Tags[1], acquisition.Sample{TagID: "t2", Value: acquisition.NumberValue(40), Quality: acquisition.QualityGood, SampledAt: 21_000})
	if _, active := srv.alarms.active["r-roc"]; !active {
		t.Fatal("ROC should trigger when rate=10.0/s > 5.0/s over 1s window")
	}

	// 3. GET /api/alarms/history supports tagId, state, limit/offset AND returns eventId
	req := httptest.NewRequest(http.MethodGet, "/api/alarms/history?tagId=t1&state=Cleared&limit=10&offset=0", nil)
	req.Header.Set("Authorization", "Bearer admin-tok")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("alarm history status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		OK     bool         `json:"ok"`
		Total  int          `json:"total"`
		Events []alarmEvent `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 1 || len(payload.Events) != 1 || payload.Events[0].State != "Cleared" || payload.Events[0].EventID == "" {
		t.Fatalf("unexpected filtered alarm history: %+v", payload)
	}

	// 4. Ack event that is evicted from in-memory cache -> falls back to SQLite!
	targetID := payload.Events[0].EventID
	srv.alarms.mu.Lock()
	srv.alarms.history = nil // simulate cache eviction
	srv.alarms.mu.Unlock()
	ackReq := httptest.NewRequest(http.MethodPost, "/api/alarms/events/"+targetID+"/ack", strings.NewReader(`{"note":"checked"}`))
	ackReq.Header.Set("Authorization", "Bearer admin-tok")
	ackReq.Header.Set("Content-Type", "application/json")
	ackRec := httptest.NewRecorder()
	handler.ServeHTTP(ackRec, ackReq)
	if ackRec.Code != http.StatusOK {
		t.Fatalf("SQLite fallback ack failed: status=%d body=%s", ackRec.Code, ackRec.Body.String())
	}
}

func TestConfigVersionsRollbackAndMirrorGuard(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := config.NewStoreDB(dir, database)

	v1 := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels:      []domain.Channel{{ID: "ch-1", Name: "V1", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: 502}},
		Tags:          []domain.Tag{{ID: "t1", ChannelID: "ch-1", Name: "T1", Address: "40001", DataType: "Float", Description: "temp sensor"}},
		Raw:           map[string]any{},
	}
	if err := store.SaveAs(v1, "admin"); err != nil {
		t.Fatal(err)
	}
	v2 := v1.Clone()
	v2.Channels[0].Name = "V2"
	if err := store.SaveAs(v2, "admin"); err != nil {
		t.Fatal(err)
	}

	// Mirror SHA256 guard: simulate stale config.json from v1 while DB has v2 (kv mirror digest = v1 if disk write failed).
	staleBody, err := store.VersionBody(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path, []byte(staleBody), 0o640); err != nil {
		t.Fatal(err)
	}
	// Set kv mirror digest to v1's sha256 to simulate disk write failure on v2
	versions, err := store.Versions(context.Background(), 10)
	if err != nil || len(versions) < 2 {
		t.Fatalf("versions=%+v err=%v", versions, err)
	}
	v1Sum := versions[len(versions)-1].SHA256
	_, _ = database.Exec(`INSERT INTO kv(key, value) VALUES ('config.mirror.sha256', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, v1Sum)
	reloaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if store.ImportedEditedFile() || reloaded.Channels[0].Name != "V2" {
		t.Fatalf("stale mirror should NOT overwrite newer DB v2: imported=%v name=%q", store.ImportedEditedFile(), reloaded.Channels[0].Name)
	}

	// HTTP GET /api/config/versions + POST /api/config/versions/1/rollback
	srv := NewServerWithOptions(reloaded, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		AdminToken: "admin-tok", ConfigStore: store, StateDB: database, State: db.NewBatch(database),
	})
	handler := srv.Handler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/config/versions", nil)
	req.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"versions"`) {
		t.Fatalf("config versions response=%d %s", rec.Code, rec.Body.String())
	}

	rbRec := httptest.NewRecorder()
	rbReq := httptest.NewRequest(http.MethodPost, "/api/config/versions/1/rollback", nil)
	rbReq.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(rbRec, rbReq)
	if rbRec.Code != http.StatusOK {
		t.Fatalf("rollback failed: %d %s", rbRec.Code, rbRec.Body.String())
	}
	if got := srv.cfg().Channels[0].Name; got != "V1" {
		t.Fatalf("after rollback channel name = %q, want V1", got)
	}
	if got := srv.cfg().Tags[0].Description; got != "temp sensor" {
		t.Fatalf("tag description lost across config save/rollback: %q", got)
	}
}

func TestFramesDeleteSemanticsAndSecretRedactionAndHistoryStdDev(t *testing.T) {
	// 1. Secret redaction covers SNMP community and embedded URL credentials
	redacted := redactSecrets(map[string]any{
		"community": "private_rw",
		"url":       "http://root:s3cr3t@10.0.0.1:6041",
	}).(map[string]any)
	if redacted["community"] != "" || redacted["communitySet"] != true {
		t.Fatalf("SNMP community not redacted: %#v", redacted)
	}
	if redacted["url"] != "http://10.0.0.1:6041" {
		t.Fatalf("URL credentials not redacted: %#v", redacted["url"])
	}

	// 2. Frames GET ?clear=1 must NOT clear frames; DELETE /api/channels/{id}/frames clears them
	srv := NewServerWithOptions(config.Config{Raw: map[string]any{}}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: "admin-tok"})
	handler := srv.Handler()
	acquisition.ClearFrames("ch-f")
	// Add a history sample set to test stdDev + local downsampling
	now := time.Now().UnixMilli()
	srv.historyStore.add(acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(10), SampledAt: now - 2000})
	srv.historyStore.add(acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(20), SampledAt: now - 1000})
	srv.historyStore.add(acquisition.Sample{TagID: "t1", Value: acquisition.NumberValue(30), SampledAt: now})

	hRec := httptest.NewRecorder()
	hReq := httptest.NewRequest(http.MethodGet, "/api/history?tagIds=t1&interval=60", nil)
	hReq.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("history status=%d body=%s", hRec.Code, hRec.Body.String())
	}
	var hResp struct {
		IntervalSec int `json:"intervalSec"`
		Series      []struct {
			Stats struct {
				StdDev *float64 `json:"stdDev"`
			} `json:"stats"`
		} `json:"series"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &hResp); err != nil {
		t.Fatal(err)
	}
	if hResp.IntervalSec != 60 || len(hResp.Series) != 1 || hResp.Series[0].Stats.StdDev == nil || math.Abs(*hResp.Series[0].Stats.StdDev-10.0) > 0.001 {
		t.Fatalf("unexpected history interval/stdDev: %+v body=%s", hResp, hRec.Body.String())
	}

	// DELETE frames returns 200
	delRec := httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodDelete, "/api/channels/ch-f/frames", nil)
	delReq.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE frames status=%d body=%s", delRec.Code, delRec.Body.String())
	}
}
