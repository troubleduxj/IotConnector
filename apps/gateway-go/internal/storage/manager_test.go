package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
)

func mockTDengineServer(t *testing.T) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var sqls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		q := strings.TrimSpace(string(body))
		mu.Lock()
		sqls = append(sqls, q)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		upper := strings.ToUpper(q)
		switch {
		case strings.HasPrefix(upper, "SELECT SERVER_VERSION"):
			_, _ = w.Write([]byte(`{"code":0,"head":["server_version()"],"data":[["3.3.2.0"]]}`))
		case upper == "SHOW DATABASES":
			_, _ = w.Write([]byte(`{"code":0,"head":["name","keep"],"data":[["factory_bridge","365d,365d,365d"]]}`))
		case strings.HasPrefix(upper, "SHOW ") && strings.HasSuffix(upper, ".STABLES"):
			_, _ = w.Write([]byte(`{"code":0,"head":["stable_name","tables"],"data":[["st_factory_equipment",4]]}`))
		case strings.HasPrefix(upper, "SHOW ") && strings.HasSuffix(upper, ".TABLES"):
			_, _ = w.Write([]byte(`{"code":0,"head":["table_name"],"data":[["tb_01"],["snap_oven"]]}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &sqls, &mu
}

func TestManagerMultiSinkFanoutIsolationAndOutbox(t *testing.T) {
	database, batch := openState(t)
	okSrv, sqls, mu := mockTDengineServer(t)

	// Sink A: healthy TDengine receiving ch-1 only; Sink B: unreachable TDengine receiving all channels
	mgr := NewManager(ManagerOptions{
		Deps: RuntimeDeps{StateDB: database, State: batch},
		Initial: []SinkConfig{
			{
				ID: "td-a", Name: "TD A", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": okSrv.URL, "user": "root", "password": "p", "database": "factory_bridge", "superTable": "st_factory_equipment"},
				Routing: RoutingPolicy{Mode: "channels", ChannelIDs: []string{"ch-1"}, WriteAlarms: true, IsPrimaryReader: true},
			},
			{
				ID: "td-b", Name: "TD B (offline)", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": "http://127.0.0.1:1", "user": "root", "password": "p", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "all", WriteAlarms: false},
			},
		},
	})
	defer mgr.Close()

	mgr.EnqueuePoint(acquisition.Tag{ID: "t1", Name: "Temp", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{TagID: "t1", SampledAt: 1000, Value: acquisition.NumberValue(42.5)})
	mgr.EnqueuePoint(acquisition.Tag{ID: "t2", Name: "Press", ChannelID: "ch-2", DataType: "Float"}, acquisition.Sample{TagID: "t2", SampledAt: 1001, Value: acquisition.NumberValue(3.1)})
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	obA, ok := mgr.OutboxSnapshot("td-a", 10)
	if !ok || obA.Queued != 1 {
		t.Fatalf("expected td-a queued=1 (channel filter ch-1), got %+v", obA)
	}
	obB, ok := mgr.OutboxSnapshot("td-b", 10)
	if !ok || obB.Queued != 2 {
		t.Fatalf("expected td-b queued=2 (all channels), got %+v", obB)
	}

	// Parallel flush: td-b fails, but td-a must succeed without being blocked
	mgr.FlushAll(context.Background())
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	obA, _ = mgr.OutboxSnapshot("td-a", 10)
	obB, _ = mgr.OutboxSnapshot("td-b", 10)
	if obA.Queued != 0 || obA.Written != 1 {
		t.Fatalf("expected td-a flushed cleanly, got %+v", obA)
	}
	if obB.Queued != 2 || obB.LastError == "" {
		t.Fatalf("expected td-b still queued with error, got %+v", obB)
	}

	// Restart Manager and confirm td-b's outbox survives isolated by sink_id
	mgr2 := NewManager(ManagerOptions{
		Deps: RuntimeDeps{StateDB: database, State: batch},
		Initial: []SinkConfig{
			{
				ID: "td-a", Name: "TD A", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": okSrv.URL, "user": "root", "password": "p", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "channels", ChannelIDs: []string{"ch-1"}},
			},
			{
				ID: "td-b", Name: "TD B", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": "http://127.0.0.1:1", "user": "root", "password": "p", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "all"},
			},
		},
	})
	defer mgr2.Close()

	obB2, _ := mgr2.OutboxSnapshot("td-b", 10)
	if obB2.Queued != 2 || len(obB2.Preview) != 2 {
		t.Fatalf("expected td-b outbox recovered after restart, got %+v", obB2)
	}
	purged, err := mgr2.PurgeSinkOutbox(context.Background(), "td-b")
	if err != nil || purged != 2 {
		t.Fatalf("expected purge=2, got %d err=%v", purged, err)
	}
	obB2, _ = mgr2.OutboxSnapshot("td-b", 10)
	if obB2.Queued != 0 {
		t.Fatalf("expected td-b queued=0 after purge, got %d", obB2.Queued)
	}

	// Test 3-step TestConnection, InspectSchema, ApplyRetention, WriteSnapshot on TDengine & SQLite
	rep, err := mgr2.TestSink(context.Background(), "td-a")
	if err != nil || !rep.OK || len(rep.Steps) < 3 || rep.Version != "3.3.2.0" {
		t.Fatalf("unexpected test report: %+v err=%v", rep, err)
	}
	schema, err := mgr2.InspectSchema(context.Background(), "td-a")
	if err != nil || schema.RetentionDays != 365 || schema.SubtableCount != 4 || schema.TableCount != 2 {
		t.Fatalf("unexpected tdengine schema: %+v err=%v", schema, err)
	}
	if err := mgr2.ApplyRetention(context.Background(), "td-a", RetentionConfig{KeepDays: 180}); err != nil {
		t.Fatalf("apply retention failed: %v", err)
	}

	// Dual-write snapshot to both td-a and built-in local-sqlite
	rec := SnapshotRecord{
		Table:   "snap_oven",
		BatchID: "B-001",
		Fields:  []SnapshotField{{Column: "temp", DataType: "Float", Value: 88.5}, {Column: "ok", DataType: "Bool", Value: true}},
	}
	if err := mgr2.WriteSnapshot(context.Background(), []string{"td-a", LocalSQLiteSinkID}, rec); err != nil {
		t.Fatalf("dual snapshot write failed: %v", err)
	}
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	localSchema, err := mgr2.InspectSchema(context.Background(), LocalSQLiteSinkID)
	if err != nil || localSchema.Engine != "sqlite" || len(localSchema.Tables) == 0 {
		t.Fatalf("unexpected sqlite schema: %+v err=%v", localSchema, err)
	}
	foundSnap := false
	for _, tbl := range localSchema.Tables {
		if tbl.Name == "storage_snapshots" && tbl.Rows == 1 {
			foundSnap = true
		}
	}
	if !foundSnap {
		t.Fatalf("expected storage_snapshots rows=1 in sqlite schema, got %+v", localSchema.Tables)
	}

	mu.Lock()
	joined := strings.Join(*sqls, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "ALTER DATABASE factory_bridge KEEP 180") {
		t.Fatalf("expected ALTER DATABASE KEEP 180 SQL, got:\n%s", joined)
	}
	if !strings.Contains(joined, "INSERT INTO factory_bridge.snap_oven") {
		t.Fatalf("expected snapshot INSERT SQL, got:\n%s", joined)
	}
}

func TestResolveEnvValueAndHotReconfigure(t *testing.T) {
	t.Setenv("FB_TEST_SECRET_PASS", "super-secret-123")
	if got := ResolveEnvValue("${ENV:FB_TEST_SECRET_PASS}"); got != "super-secret-123" {
		t.Fatalf("expected resolved env value, got %q", got)
	}
	if got := ResolveEnvValue("plain-pass"); got != "plain-pass" {
		t.Fatalf("expected plain value untouched, got %q", got)
	}

	srv, _, _ := mockTDengineServer(t)
	mgr := NewManager(ManagerOptions{
		Initial: []SinkConfig{
			{
				ID: "s1", Name: "Initial", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": srv.URL, "user": "root", "password": "${ENV:FB_TEST_SECRET_PASS}", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "all"},
			},
		},
	})
	defer mgr.Close()

	// Routing-only change must NOT close/recreate backend (preserves written count)
	mgr.EnqueuePoint(acquisition.Tag{ID: "t1", Name: "T1", ChannelID: "c1", DataType: "Float"}, acquisition.Sample{TagID: "t1", SampledAt: 1000, Value: acquisition.NumberValue(1)})
	mgr.FlushAll(context.Background())

	if err := mgr.Reconfigure(context.Background(), []SinkConfig{
		{
			ID: "s1", Name: "Renamed", Driver: "tdengine", Enabled: true,
			Params:  map[string]any{"url": srv.URL, "user": "root", "password": "${ENV:FB_TEST_SECRET_PASS}", "database": "factory_bridge"},
			Routing: RoutingPolicy{Mode: "rules_only"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	statuses := mgr.ListStatuses()
	if len(statuses) != 1 || statuses[0].Name != "Renamed" || statuses[0].Written != 1 || statuses[0].RoutingMode != "rules_only" {
		t.Fatalf("expected hot in-place routing update preserving counters, got %+v", statuses)
	}
}
