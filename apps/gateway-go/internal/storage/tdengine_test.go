package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

func TestWriterQueuesAndFlushesToTDengine(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, string(body))
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()
	writer := New(Config{URL: server.URL, User: "root", Password: "taosdata", Database: "factory_bridge", SuperTable: "st_factory_equipment", QueueFile: filepath.Join(t.TempDir(), "outbox.json")})
	writer.Enqueue(acquisition.Tag{ID: "tag-1", Name: "Temperature", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{TagID: "tag-1", SampledAt: 1000, Value: acquisition.NumberValue(12.5)})
	if writer.Status().Queued != 1 {
		t.Fatalf("queued=%d", writer.Status().Queued)
	}
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := writer.Status()
	if status.Queued != 0 || status.Written != 1 || status.State != "online" {
		t.Fatalf("unexpected status: %#v", status)
	}
	if len(requests) != 3 || !strings.Contains(requests[2], "INSERT INTO") {
		t.Fatalf("unexpected SQL requests: %#v", requests)
	}
}

func TestWriterRecoversOutboxWhenTDengineIsOffline(t *testing.T) {
	database, batch := openState(t)
	first := New(Config{URL: "http://127.0.0.1:1", StateDB: database, State: batch})
	first.Enqueue(acquisition.Tag{ID: "tag-1", Name: "Temperature", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{TagID: "tag-1", SampledAt: 1000, Value: acquisition.NumberValue(12.5)})
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered := New(Config{URL: "http://127.0.0.1:1", StateDB: database, State: batch})
	if recovered.Status().Queued != 1 {
		t.Fatalf("recovered queued=%d", recovered.Status().Queued)
	}
}

func TestWriterSegmentsLargeInsertBatch(t *testing.T) {
	var inserts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "INSERT INTO") {
			inserts.Add(1)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()

	writer := New(Config{URL: server.URL, QueueFile: filepath.Join(t.TempDir(), "outbox.json")})
	for i := 0; i < 501; i++ {
		writer.Enqueue(acquisition.Tag{ID: "tag-1", Name: "Temperature", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{
			TagID: "tag-1", SampledAt: int64(i), Value: acquisition.NumberValue(float64(i)),
		})
	}
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := writer.Status().Queued; got != 1 {
		t.Fatalf("first flush should leave one point queued, got %d", got)
	}
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := writer.Status()
	if status.Queued != 0 || status.Written != 501 || inserts.Load() != 2 {
		t.Fatalf("unexpected segmented flush: status=%#v inserts=%d", status, inserts.Load())
	}
}

// 发送与入队交错、发送中队首溢出时，按 id 删除已发送的条目，不误删新入队的点，重启后队列与内存一致。
func TestWriterOutboxSurvivesRestartAfterPartialFlush(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()
	database, batch := openState(t)
	writer := New(Config{URL: server.URL, StateDB: database, State: batch})
	tag := acquisition.Tag{ID: "tag-1", Name: "Temperature", ChannelID: "ch-1", DataType: "Float"}
	for i := 0; i < maxInsertPoints+20; i++ {
		writer.Enqueue(tag, acquisition.Sample{TagID: "tag-1", SampledAt: int64(i), Value: acquisition.NumberValue(float64(i))})
	}
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var rows int
	_ = database.QueryRow(`SELECT COUNT(*) FROM outbox_points`).Scan(&rows)
	if rows != 20 || writer.Status().Queued != 20 {
		t.Fatalf("after partial flush: rows=%d queued=%d", rows, writer.Status().Queued)
	}
	restarted := New(Config{URL: server.URL, StateDB: database, State: batch})
	if restarted.Status().Queued != 20 {
		t.Fatalf("restart queued=%d", restarted.Status().Queued)
	}
	// 重启后继续分配的 id 不得与残留行冲突
	restarted.Enqueue(tag, acquisition.Sample{TagID: "tag-1", SampledAt: 9999, Value: acquisition.NumberValue(1)})
	if err := batch.Flush(context.Background()); err != nil {
		t.Fatalf("id collision after restart: %v", err)
	}
}

// G5：旧 JSON 队列（含分段文件）在首次启动时导入 SQLite，导入落盘后原文件改名为 .migrated。
func TestWriterImportsLegacyJSONOutbox(t *testing.T) {
	dir := t.TempDir()
	queueFile := filepath.Join(dir, "outbox.json")
	alarmFile := filepath.Join(dir, "alarm-outbox.json")
	mustWrite(t, queueFile, `[]`)
	mustWrite(t, queueFile+".part-000000", `[{"tagId":"a","tagName":"A","channel":"c","dataType":"Float","value":1,"ts":1},{"tagId":"a","tagName":"A","channel":"c","dataType":"Float","value":2,"ts":2}]`)
	mustWrite(t, queueFile+".part-000001", `[{"tagId":"b","tagName":"B","channel":"c","dataType":"Float","value":3,"ts":3}]`)
	mustWrite(t, alarmFile, `[{"ID":"e1","RuleID":"r1","TagID":"a","State":"Active","Timestamp":5}]`)
	database, batch := openState(t)
	writer := New(Config{URL: "http://127.0.0.1:1", StateDB: database, State: batch, QueueFile: queueFile, AlarmQueueFile: alarmFile})
	if got := writer.Status().Queued; got != 4 {
		t.Fatalf("imported queued=%d want 4 (3 points + 1 alarm)", got)
	}
	for _, f := range []string{queueFile, queueFile + ".part-000000", queueFile + ".part-000001", alarmFile} {
		if _, err := os.Stat(f + ".migrated"); err != nil {
			t.Fatalf("%s not renamed: %v", f, err)
		}
	}
	again := New(Config{URL: "http://127.0.0.1:1", StateDB: database, State: batch, QueueFile: queueFile, AlarmQueueFile: alarmFile})
	if got := again.Status().Queued; got != 4 {
		t.Fatalf("second start queued=%d (must not import twice)", got)
	}
}

func openState(t *testing.T) (*db.DB, *db.Batch) {
	t.Helper()
	database, err := db.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database, db.NewBatch(database)
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWriterDropsOldestWhenOutboxCapacityIsReached(t *testing.T) {
	writer := New(Config{URL: "http://127.0.0.1:1", MaxQueue: 2})
	for i := 0; i < 3; i++ {
		writer.Enqueue(acquisition.Tag{ID: "tag-1", Name: "Temperature"}, acquisition.Sample{TagID: "tag-1", SampledAt: int64(i), Value: acquisition.NumberValue(float64(i))})
	}
	status := writer.Status()
	if status.Queued != 2 || status.Dropped != 1 {
		t.Fatalf("unexpected capacity status: %#v", status)
	}
}

func TestWriterRecoversAfterTDengineWriteFailure(t *testing.T) {
	var available atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !available.Load() {
			http.Error(w, "simulated TDengine outage", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()

	writer := New(Config{URL: server.URL, QueueFile: filepath.Join(t.TempDir(), "outbox.json")})
	writer.Enqueue(acquisition.Tag{ID: "tag-1", Name: "Temperature", ChannelID: "ch-1", DataType: "Float"}, acquisition.Sample{TagID: "tag-1", SampledAt: 1000, Value: acquisition.NumberValue(12.5)})
	if err := writer.Flush(context.Background()); err == nil {
		t.Fatal("expected simulated TDengine outage")
	}
	failed := writer.Status()
	if failed.State != "offline" || failed.Queued != 1 {
		t.Fatalf("outage should preserve queue: %#v", failed)
	}

	available.Store(true)
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered := writer.Status()
	if recovered.State != "online" || recovered.Queued != 0 || recovered.Written != 1 {
		t.Fatalf("unexpected recovery status: %#v", recovered)
	}
}

// 全新时序库（数据库不存在）：首次 Flush 时自动建库建表并转为 online，不需要人工点"创建数据库"；
// 之后的 Flush 不再重复建库。
func TestFlushInitializesFreshDatabaseOnce(t *testing.T) {
	var creates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "CREATE DATABASE") {
			creates.Add(1)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()
	writer := New(Config{URL: server.URL, User: "root", Password: "p", Database: "factory_bridge", SuperTable: "st_factory_equipment"})
	if writer.Status().State != "offline" {
		t.Fatalf("initial state = %q", writer.Status().State)
	}
	for i := 0; i < 3; i++ {
		if err := writer.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if writer.Status().State != "online" {
		t.Fatalf("state after flush = %q, want online", writer.Status().State)
	}
	if n := creates.Load(); n != 1 {
		t.Fatalf("CREATE DATABASE sent %d times, want 1", n)
	}
}

func TestFlushAlarmOnlyQueueDoesNotEmitEmptyInsertSQL(t *testing.T) {
	var emptyInserts atomic.Int32
	var alarmInserts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		sql := strings.TrimSpace(string(bodyBytes))
		if sql == "INSERT INTO" || sql == "INSERT INTO " {
			emptyInserts.Add(1)
			http.Error(w, "syntax error", http.StatusBadRequest)
			return
		}
		if strings.Contains(sql, "INSERT INTO") && strings.Contains(sql, "alarm_events") {
			alarmInserts.Add(1)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()

	writer := New(Config{URL: server.URL, User: "root", Password: "p", Database: "factory_bridge", SuperTable: "st_factory_equipment"})
	writer.EnqueueAlarmEvent(AlarmEvent{ID: "alm-1", RuleID: "r1", TagID: "t1", TagName: "Temp", Channel: "ch1", State: "Active", Kind: "high", Threshold: 80, Value: 95, Timestamp: 1000, Message: "high"})

	if err := writer.Flush(context.Background()); err != nil {
		t.Fatalf("first flush failed: %v", err)
	}
	// Second flush must be a no-op (alarm was dequeued, no duplicate alarm writes).
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatalf("second flush failed: %v", err)
	}
	if emptyInserts.Load() != 0 {
		t.Fatalf("empty INSERT INTO SQL was sent %d times", emptyInserts.Load())
	}
	if alarmInserts.Load() != 1 {
		t.Fatalf("alarm inserted %d times, want 1", alarmInserts.Load())
	}
}

func TestWriterV2SchemaStringQualityIntervalAndMissingTable(t *testing.T) {
	var seenSQL []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		sql := strings.TrimSpace(string(bodyBytes))
		seenSQL = append(seenSQL, sql)
		w.Header().Set("content-type", "application/json")
		if strings.Contains(sql, ChildTableName("missing-tag")) {
			_, _ = w.Write([]byte(`{"code":9731,"desc":"Table does not exist"}`))
			return
		}
		if strings.Contains(sql, "INTERVAL(60s)") {
			_, _ = w.Write([]byte(`{"code":0,"data":[[1700000000000,25.5,20.0,30.0,12]]}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer server.Close()

	writer := New(Config{URL: server.URL, User: "root", Password: "p", Database: "factory_bridge", SuperTable: "st_factory_equipment"})
	// Enqueue both a numeric sample with Uncertain quality and a String sample
	writer.Enqueue(
		acquisition.Tag{ID: "tag-num", Name: "Temp", ChannelID: "ch-1", DataType: "Float"},
		acquisition.Sample{TagID: "tag-num", SampledAt: 1000, Value: acquisition.NumberValue(25.5), Quality: acquisition.QualityUncertain},
	)
	writer.Enqueue(
		acquisition.Tag{ID: "tag-str", Name: "BatchCode", ChannelID: "ch-1", DataType: "String"},
		acquisition.Sample{TagID: "tag-str", SampledAt: 2000, Value: acquisition.StringValue("LOT-42"), Quality: acquisition.QualityGood},
	)
	if err := writer.Flush(context.Background()); err != nil {
		t.Fatalf("flush v2 failed: %v", err)
	}
	joined := strings.Join(seenSQL, "\n")
	if !strings.Contains(joined, "quality TINYINT, str_val NCHAR(256)") {
		t.Fatalf("expected v2 super-table schema, got:\n%s", joined)
	}
	if !strings.Contains(joined, ChildTableName("tag-num")) || !strings.Contains(joined, ChildTableName("tag-str")) {
		t.Fatalf("expected tag.ID-based subtables, got:\n%s", joined)
	}
	if !strings.Contains(joined, "VALUES (2000,NULL,0,'LOT-42')") {
		t.Fatalf("expected String sample written to str_val with NULL val, got:\n%s", joined)
	}

	// QueryHistory with INTERVAL(60s) and one missing subtable must not fail
	res, err := writer.QueryHistory(context.Background(), []QueryTag{
		{ID: "missing-tag", Name: "DoesNotExist"},
		{ID: "tag-num", Name: "Temp"},
	}, 1000, 9999999999999, 60)
	if err != nil {
		t.Fatalf("QueryHistory failed despite missing-table tolerance: %v", err)
	}
	if len(res["missing-tag"]) != 0 {
		t.Fatalf("expected empty slice for missing tag, got %#v", res["missing-tag"])
	}
	if len(res["tag-num"]) != 1 || res["tag-num"][0].Value != 25.5 || res["tag-num"][0].Count != 12 {
		t.Fatalf("unexpected downsampled series: %#v", res["tag-num"])
	}
}
