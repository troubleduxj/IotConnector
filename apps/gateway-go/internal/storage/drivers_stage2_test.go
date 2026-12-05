package storage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
)

type mockInfluxState struct {
	mu            sync.Mutex
	bucketCreated bool
	retentionSec  int64
	writtenLines  []string
	failWrites    atomic.Bool
}

func startMockInfluxServer(t *testing.T, initialBucket bool) (*httptest.Server, *mockInfluxState) {
	t.Helper()
	st := &mockInfluxState{bucketCreated: initialBucket, retentionSec: 365 * 86400}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"pass","version":"2.7.10"}`))
			return
		}
		if r.Header.Get("Authorization") != "Token test-tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthorized","message":"invalid token"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/orgs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"orgs":[{"id":"org-01","name":"factory"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/buckets":
			st.mu.Lock()
			exists := st.bucketCreated
			retSec := st.retentionSec
			st.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if !exists {
				_, _ = w.Write([]byte(`{"buckets":[]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"buckets": []map[string]any{{
					"id":             "bkt-01",
					"orgID":          "org-01",
					"name":           "factory_bridge",
					"retentionRules": []map[string]any{{"type": "expire", "everySeconds": retSec}},
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/buckets":
			var body struct {
				RetentionRules []struct {
					EverySeconds int64 `json:"everySeconds"`
				} `json:"retentionRules"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.bucketCreated = true
			if len(body.RetentionRules) > 0 {
				st.retentionSec = body.RetentionRules[0].EverySeconds
			}
			st.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"bkt-01","orgID":"org-01","name":"factory_bridge"}`))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v2/buckets/"):
			var body struct {
				RetentionRules []struct {
					EverySeconds int64 `json:"everySeconds"`
				} `json:"retentionRules"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			if len(body.RetentionRules) > 0 {
				st.retentionSec = body.RetentionRules[0].EverySeconds
			}
			st.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"bkt-01","name":"factory_bridge"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/write":
			if st.failWrites.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"unavailable","message":"simulated outage"}`))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			st.mu.Lock()
			st.writtenLines = append(st.writtenLines, string(raw))
			st.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/query":
			raw, _ := io.ReadAll(r.Body)
			flux := string(raw)
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			switch {
			case strings.Contains(flux, "schema.measurements"):
				_, _ = w.Write([]byte("#datatype,string,long,string\n,result,table,_value\n,_result,0,fb_points\n,_result,0,snap_oven\n"))
			case strings.Contains(flux, "aggregateWindow"):
				csvBody := strings.Join([]string{
					"#group,false,false,true,true,false,false",
					"#datatype,string,long,string,string,dateTime:RFC3339,double",
					",result,table,tag_id,_field,_time,_value",
					",avg,0,t1,val,2026-01-01T00:00:00Z,50.5",
					"",
					",result,table,tag_id,_field,_time,_value",
					",min,0,t1,val,2026-01-01T00:00:00Z,48.0",
					"",
					",result,table,tag_id,_field,_time,_value",
					",max,0,t1,val,2026-01-01T00:00:00Z,53.0",
					"",
					",result,table,tag_id,_field,_time,_value",
					",count,0,t1,val,2026-01-01T00:00:00Z,6",
				}, "\n")
				_, _ = w.Write([]byte(csvBody))
			default:
				csvBody := strings.Join([]string{
					",result,table,tag_id,_field,_time,_value",
					",raw,0,t1,val,2026-01-01T00:00:01Z,42.5",
					",raw,0,t1,q,2026-01-01T00:00:01Z,0",
				}, "\n")
				_, _ = w.Write([]byte(csvBody))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

type mockIoTDBState struct {
	mu      sync.Mutex
	sqls    []string
	tablets []map[string]any
	ttlMs   int64
}

func startMockIoTDBServer(t *testing.T) (*httptest.Server, *mockIoTDBState) {
	t.Helper()
	st := &mockIoTDBState{ttlMs: 365 * 86400 * 1000}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ping" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":200,"message":"SUCCESS_STATUS"}`))
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "root" || pass != "iotdb-pw" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"message":"unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v2/insertAlignedTablet":
			var tablet map[string]any
			_ = json.NewDecoder(r.Body).Decode(&tablet)
			st.mu.Lock()
			st.tablets = append(st.tablets, tablet)
			st.mu.Unlock()
			_, _ = w.Write([]byte(`{"code":200,"message":"SUCCESS_STATUS"}`))
		case "/rest/v2/nonQuery":
			var req struct{ SQL string `json:"sql"` }
			_ = json.NewDecoder(r.Body).Decode(&req)
			st.mu.Lock()
			st.sqls = append(st.sqls, req.SQL)
			if strings.HasPrefix(strings.ToUpper(req.SQL), "SET TTL TO") {
				parts := strings.Fields(req.SQL)
				if len(parts) >= 5 {
					var ms int64
					if json.Unmarshal([]byte(parts[len(parts)-1]), &ms) == nil {
						st.ttlMs = ms
					}
				}
			}
			st.mu.Unlock()
			_, _ = w.Write([]byte(`{"code":200,"message":"Execute successfully"}`))
		case "/rest/v2/query":
			var req struct{ SQL string `json:"sql"` }
			_ = json.NewDecoder(r.Body).Decode(&req)
			st.mu.Lock()
			st.sqls = append(st.sqls, req.SQL)
			ttl := st.ttlMs
			st.mu.Unlock()
			upper := strings.ToUpper(strings.TrimSpace(req.SQL))
			switch {
			case upper == "SHOW VERSION":
				_, _ = w.Write([]byte(`{"expressions":["Version"],"values":[["1.3.3"]],"code":200}`))
			case strings.HasPrefix(upper, "SHOW DATABASES"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"expressions": []string{"Database", "TTL(ms)"},
					"values":      [][]any{{"root.factory_bridge"}, {ttl}},
					"code":        200,
				})
			case strings.HasPrefix(upper, "COUNT TIMESERIES"):
				_, _ = w.Write([]byte(`{"expressions":["count(timeseries)"],"values":[[12]],"code":200}`))
			case strings.HasPrefix(upper, "SHOW DEVICES"):
				_, _ = w.Write([]byte(`{"expressions":["Device","IsAligned"],"values":[["root.factory_bridge.ch_1.t1","root.factory_bridge.snapshots.snap_oven"],["true","true"]],"code":200}`))
			case strings.Contains(upper, "GROUP BY"):
				_, _ = w.Write([]byte(`{"expressions":["AVG(val)","MIN_VALUE(val)","MAX_VALUE(val)","COUNT(val)"],"timestamps":[1700000000000],"values":[[75.2],[70.0],[80.4],[10]],"code":200}`))
			default:
				_, _ = w.Write([]byte(`{"expressions":["root.factory_bridge.ch_1.t1.val","root.factory_bridge.ch_1.t1.quality","root.factory_bridge.ch_1.t1.str_val"],"timestamps":[1700000001000],"values":[[61.5],[0],[""]],"code":200}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func TestInfluxDB2DriverFullContract(t *testing.T) {
	srv, st := startMockInfluxServer(t, false)
	drv, ok := GetDriver("influxdb2")
	if !ok {
		t.Fatal("influxdb2 driver not registered")
	}
	cfg := SinkConfig{
		ID: "influx_1", Name: "Influx", Driver: "influxdb2", Enabled: true,
		Params: map[string]any{
			"url": srv.URL, "org": "factory", "bucket": "factory_bridge",
			"token": "test-tok-123", "measurement": "fb_points", "keepDays": 180,
		},
	}
	backend, err := drv.Open(cfg, RuntimeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	ctx := context.Background()

	// 1. TestConnection reports 3 steps even before bucket exists
	rep := backend.TestConnection(ctx)
	if !rep.OK || len(rep.Steps) != 3 || rep.Version != "2.7.10" {
		t.Fatalf("unexpected influx test report: %+v", rep)
	}

	// 2. InitSchema creates bucket with 180d retention
	if err := backend.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema failed: %v", err)
	}
	st.mu.Lock()
	created, retSec := st.bucketCreated, st.retentionSec
	st.mu.Unlock()
	if !created || retSec != 180*86400 {
		t.Fatalf("expected bucket created with 180d retention, got created=%v retSec=%d", created, retSec)
	}

	// 3. WritePoints (numeric + string with special chars), WriteAlarms, WriteSnapshot
	err = backend.WritePoints(ctx, []Point{
		{TagID: "t1", TagName: "Boiler Temp, #1", Channel: "ch 1", DataType: "Float", Value: 42.5, Quality: 0, Timestamp: 1700000001000},
		{TagID: "t2", TagName: "Mode", Channel: "ch 1", DataType: "String", StrVal: `AUTO "A"`, Quality: 0, Timestamp: 1700000002000},
	})
	if err != nil {
		t.Fatalf("WritePoints failed: %v", err)
	}
	err = backend.WriteAlarms(ctx, []AlarmEvent{{
		ID: "ev1", RuleID: "r1", TagID: "t1", TagName: "Temp", Channel: "ch1",
		State: "active", Kind: "high", Threshold: 80, Value: 92.5, Timestamp: 1700000003000, Message: "overheat",
	}})
	if err != nil {
		t.Fatalf("WriteAlarms failed: %v", err)
	}
	err = backend.WriteSnapshot(ctx, SnapshotRecord{
		Table: "snap_oven", BatchID: "LOT-9", Timestamp: 1700000004000,
		Fields: []SnapshotField{
			{Column: "temp", DataType: "Float", Value: 88.5},
			{Column: "running", DataType: "Bool", Value: true},
			{Column: "note", DataType: "String", Value: "ok"},
		},
	})
	if err != nil {
		t.Fatalf("WriteSnapshot failed: %v", err)
	}

	st.mu.Lock()
	allLP := strings.Join(st.writtenLines, "\n")
	st.mu.Unlock()
	if !strings.Contains(allLP, `fb_points,channel=ch\ 1,tag_id=t1,tag_name=Boiler\ Temp\,\ #1,data_type=Float val=42.5,q=0i 1700000001000`) {
		t.Fatalf("unexpected Line Protocol escaping:\n%s", allLP)
	}
	if !strings.Contains(allLP, `str_val="AUTO \"A\"",q=0i 1700000002000`) {
		t.Fatalf("missing escaped string field:\n%s", allLP)
	}
	if !strings.Contains(allLP, `snap_oven,batch_id=LOT-9 temp=88.5,running=true,note="ok" 1700000004000`) {
		t.Fatalf("unexpected snapshot line:\n%s", allLP)
	}

	// 4. QueryHistory: raw & downsampled multi-yield
	reader := backend.(HistoryReader)
	agg, err := reader.QueryHistory(ctx, []QueryTag{{ID: "t1", Name: "Temp"}}, 1700000000000, 1700000060000, 60)
	if err != nil || len(agg["t1"]) != 1 || agg["t1"][0].Value != 50.5 || agg["t1"][0].Min != 48.0 || agg["t1"][0].Max != 53.0 || agg["t1"][0].Count != 6 {
		t.Fatalf("unexpected downsampled influx query: %+v err=%v", agg, err)
	}
	raw, err := reader.QueryHistory(ctx, []QueryTag{{ID: "t1", Name: "Temp"}}, 1700000000000, 1700000060000, 0)
	if err != nil || len(raw["t1"]) != 1 || raw["t1"][0].Value != 42.5 || raw["t1"][0].Quality != "Good" {
		t.Fatalf("unexpected raw influx query: %+v err=%v", raw, err)
	}

	// 5. InspectSchema & ApplyRetention
	ov, err := backend.(SchemaInspector).InspectSchema(ctx)
	if err != nil || ov.RetentionDays != 180 || ov.TableCount != 2 {
		t.Fatalf("unexpected influx schema: %+v err=%v", ov, err)
	}
	if err := backend.(RetentionManager).ApplyRetention(ctx, RetentionConfig{KeepDays: 90}); err != nil {
		t.Fatalf("ApplyRetention failed: %v", err)
	}
	ov2, _ := backend.(SchemaInspector).InspectSchema(ctx)
	if ov2.RetentionDays != 90 {
		t.Fatalf("expected updated retentionDays=90, got %d", ov2.RetentionDays)
	}
}

func TestIoTDBDriverFullContract(t *testing.T) {
	srv, st := startMockIoTDBServer(t)
	drv, ok := GetDriver("iotdb")
	if !ok {
		t.Fatal("iotdb driver not registered")
	}
	cfg := SinkConfig{
		ID: "iotdb_1", Name: "IoTDB", Driver: "iotdb", Enabled: true,
		Params: map[string]any{
			"url": srv.URL, "user": "root", "password": "iotdb-pw",
			"database": "factory_bridge", "keepDays": 365,
		},
	}
	backend, err := drv.Open(cfg, RuntimeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	ctx := context.Background()

	// 1. 3-step TestConnection
	rep := backend.TestConnection(ctx)
	if !rep.OK || len(rep.Steps) != 3 || rep.Version != "IoTDB 1.3.3" {
		t.Fatalf("unexpected iotdb test report: %+v", rep)
	}

	// 2. InitSchema
	if err := backend.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema failed: %v", err)
	}

	// 3. WritePoints, WriteAlarms, WriteSnapshot
	if err := backend.WritePoints(ctx, []Point{
		{TagID: "t1", TagName: "Temp", Channel: "ch-1", DataType: "Float", Value: 61.5, Quality: 0, Timestamp: 1700000001000},
		{TagID: "t1", TagName: "Temp", Channel: "ch-1", DataType: "Float", Value: 62.0, Quality: 0, Timestamp: 1700000002000},
	}); err != nil {
		t.Fatalf("WritePoints failed: %v", err)
	}
	if err := backend.WriteAlarms(ctx, []AlarmEvent{{
		ID: "a1", RuleID: "r1", TagID: "t1", TagName: "Temp", Channel: "ch-1",
		State: "active", Kind: "high", Threshold: 50, Value: 61.5, Timestamp: 1700000003000, Message: "hi",
	}}); err != nil {
		t.Fatalf("WriteAlarms failed: %v", err)
	}
	if err := backend.WriteSnapshot(ctx, SnapshotRecord{
		Table: "snap_oven", BatchID: "B7", Timestamp: 1700000004000,
		Fields: []SnapshotField{
			{Column: "temp", DataType: "Float", Value: 88.5},
			{Column: "ok", DataType: "Bool", Value: true},
		},
	}); err != nil {
		t.Fatalf("WriteSnapshot failed: %v", err)
	}

	st.mu.Lock()
	tabletsCount := len(st.tablets)
	firstDevice, _ := st.tablets[0]["device"].(string)
	snapDevice, _ := st.tablets[2]["device"].(string)
	st.mu.Unlock()
	if tabletsCount != 3 || firstDevice != "root.factory_bridge.ch_1.t1" || snapDevice != "root.factory_bridge.snapshots.snap_oven" {
		t.Fatalf("unexpected iotdb tablets: count=%d first=%q snap=%q", tabletsCount, firstDevice, snapDevice)
	}

	// 4. QueryHistory: raw & GROUP BY downsampled
	reader := backend.(HistoryReader)
	agg, err := reader.QueryHistory(ctx, []QueryTag{{ID: "t1", Name: "Temp", ChannelID: "ch-1"}}, 1700000000000, 1700000060000, 60)
	if err != nil || len(agg["t1"]) != 1 || agg["t1"][0].Value != 75.2 || agg["t1"][0].Min != 70.0 || agg["t1"][0].Max != 80.4 || agg["t1"][0].Count != 10 {
		t.Fatalf("unexpected downsampled iotdb query: %+v err=%v", agg, err)
	}
	raw, err := reader.QueryHistory(ctx, []QueryTag{{ID: "t1", Name: "Temp", ChannelID: "ch-1"}}, 1700000000000, 1700000060000, 0)
	if err != nil || len(raw["t1"]) != 1 || raw["t1"][0].Value != 61.5 {
		t.Fatalf("unexpected raw iotdb query: %+v err=%v", raw, err)
	}

	// 5. InspectSchema, ApplyRetention, Purge
	ov, err := backend.(SchemaInspector).InspectSchema(ctx)
	if err != nil || ov.SubtableCount != 12 || ov.TableCount != 2 || ov.RetentionDays != 365 {
		t.Fatalf("unexpected iotdb schema: %+v err=%v", ov, err)
	}
	if err := backend.(RetentionManager).ApplyRetention(ctx, RetentionConfig{KeepDays: 60}); err != nil {
		t.Fatalf("ApplyRetention failed: %v", err)
	}
	ov2, _ := backend.(SchemaInspector).InspectSchema(ctx)
	if ov2.RetentionDays != 60 {
		t.Fatalf("expected updated TTL=60d, got %d", ov2.RetentionDays)
	}
	if err := backend.(Purger).Purge(ctx); err != nil {
		t.Fatalf("Purge failed: %v", err)
	}
}

// TestMultiActiveFanoutDualWriteAndOutageRecovery 端到端验证 TDengine + InfluxDB v2 + Apache IoTDB + SQLite
// 四引擎并存下的多活扇出、单库故障隔离与断网恢复补传、存储规则双写及跨库历史查询切换。
func TestMultiActiveFanoutDualWriteAndOutageRecovery(t *testing.T) {
	database, batch := openState(t)
	tdSrv, _, _ := mockTDengineServer(t)
	influxSrv, influxSt := startMockInfluxServer(t, true)
	iotdbSrv, iotdbSt := startMockIoTDBServer(t)

	// 模拟 InfluxDB v2 初始断网
	influxSt.failWrites.Store(true)

	mgr := NewManager(ManagerOptions{
		Deps: RuntimeDeps{StateDB: database, State: batch},
		Initial: []SinkConfig{
			{
				ID: "td_local", Name: "TDengine Edge", Driver: "tdengine", Enabled: true,
				Params:  map[string]any{"url": tdSrv.URL, "user": "root", "password": "p", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "all", WriteAlarms: true, IsPrimaryReader: true},
			},
			{
				ID: "influx_plant", Name: "InfluxDB Plant", Driver: "influxdb2", Enabled: true,
				Params:  map[string]any{"url": influxSrv.URL, "org": "factory", "bucket": "factory_bridge", "token": "test-tok-123"},
				Routing: RoutingPolicy{Mode: "all", WriteAlarms: true},
			},
			{
				ID: "iotdb_edge", Name: "IoTDB Line 1", Driver: "iotdb", Enabled: true,
				Params:  map[string]any{"url": iotdbSrv.URL, "user": "root", "password": "iotdb-pw", "database": "factory_bridge"},
				Routing: RoutingPolicy{Mode: "channels", ChannelIDs: []string{"ch-1"}, WriteAlarms: false},
			},
		},
	})
	defer mgr.Close()
	ctx := context.Background()

	// 采集样本进入多活扇出：ch-1 去 3 个库，ch-2 只去 TDengine & InfluxDB（被 IoTDB 过滤）
	mgr.EnqueuePoint(acquisition.Tag{ID: "t1", Name: "Temp", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{TagID: "t1", SampledAt: 1700000001000, Value: acquisition.NumberValue(42.5)})
	mgr.EnqueuePoint(acquisition.Tag{ID: "t2", Name: "Press", ChannelID: "ch-2", DataType: "Float"}, acquisition.Sample{TagID: "t2", SampledAt: 1700000002000, Value: acquisition.NumberValue(1.8)})
	if err := batch.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// 并行 Flush：InfluxDB 故障时，TDengine 和 IoTDB 必须零阻塞清空队列
	mgr.FlushAll(ctx)
	if err := batch.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	tdOB, _ := mgr.OutboxSnapshot("td_local", 10)
	influxOB, _ := mgr.OutboxSnapshot("influx_plant", 10)
	iotOB, _ := mgr.OutboxSnapshot("iotdb_edge", 10)
	if tdOB.Queued != 0 || tdOB.Written != 2 {
		t.Fatalf("td_local expected written=2 queued=0, got %+v", tdOB)
	}
	if iotOB.Queued != 0 || iotOB.Written != 1 {
		t.Fatalf("iotdb_edge expected channel-filtered written=1 queued=0, got %+v", iotOB)
	}
	if influxOB.Queued != 2 || influxOB.Written != 0 || influxOB.LastError == "" {
		t.Fatalf("influx_plant expected queued=2 during outage, got %+v", influxOB)
	}

	// 恢复 InfluxDB v2 网络，触发补传，确认零丢失送达
	influxSt.failWrites.Store(false)
	if err := mgr.FlushSink(ctx, "influx_plant"); err != nil {
		t.Fatalf("influx recovery flush failed: %v", err)
	}
	influxOB, _ = mgr.OutboxSnapshot("influx_plant", 10)
	if influxOB.Queued != 0 || influxOB.Written != 2 {
		t.Fatalf("influx_plant expected recovered written=2 queued=0, got %+v", influxOB)
	}

	// 存储规则双写快照至 InfluxDB v2 + Apache IoTDB
	snap := SnapshotRecord{
		Table: "snap_batch", BatchID: "LOT-2026", Timestamp: 1700000010000,
		Fields: []SnapshotField{{Column: "temp", DataType: "Float", Value: 99.1}},
	}
	if err := mgr.WriteSnapshot(ctx, []string{"influx_plant", "iotdb_edge"}, snap); err != nil {
		t.Fatalf("dual-write snapshot failed: %v", err)
	}
	influxSt.mu.Lock()
	influxLP := strings.Join(influxSt.writtenLines, "\n")
	influxSt.mu.Unlock()
	iotdbSt.mu.Lock()
	iotTablets := len(iotdbSt.tablets)
	iotdbSt.mu.Unlock()
	if !strings.Contains(influxLP, "snap_batch,batch_id=LOT-2026 temp=99.1") {
		t.Fatalf("influx missing dual-written snapshot:\n%s", influxLP)
	}
	if iotTablets < 2 {
		t.Fatalf("expected iotdb to receive telemetry + snapshot tablets, got %d", iotTablets)
	}

	// Historian 跨库查询切换：分别指定 influx_plant 与 iotdb_edge
	ptsInflux, src1, err := mgr.QueryHistory(ctx, "influx_plant", []QueryTag{{ID: "t1", ChannelID: "ch-1"}}, 1700000000000, 1700000060000, 60)
	if err != nil || src1 != "influx_plant" || len(ptsInflux["t1"]) != 1 || ptsInflux["t1"][0].Value != 50.5 {
		t.Fatalf("influx history switch failed: src=%s pts=%+v err=%v", src1, ptsInflux, err)
	}
	ptsIoT, src2, err := mgr.QueryHistory(ctx, "iotdb_edge", []QueryTag{{ID: "t1", ChannelID: "ch-1"}}, 1700000000000, 1700000060000, 60)
	if err != nil || src2 != "iotdb_edge" || len(ptsIoT["t1"]) != 1 || ptsIoT["t1"][0].Value != 75.2 {
		t.Fatalf("iotdb history switch failed: src=%s pts=%+v err=%v", src2, ptsIoT, err)
	}
}
