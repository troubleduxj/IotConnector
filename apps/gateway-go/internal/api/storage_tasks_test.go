package api

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

// TestStorageTaskEngineConcurrentSamplesAndSync verifies that concurrent driver
// callbacks and repeated sync() calls do not trigger concurrent map writes or
// leak cycle goroutines.
func TestStorageTaskEngineConcurrentSamplesAndSync(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer ts.Close()

	writer := storage.New(storage.Config{URL: ts.URL, User: "root", Password: "p", Database: "fb_test", SuperTable: "st_test"})
	cfg := config.Config{
		Raw: map[string]any{
			"storageTasks": []any{
				map[string]any{
					"id": "task-cycle", "name": "Cycle", "table": "t_cycle", "enabled": true,
					"trigger":  map[string]any{"mode": "cycle", "intervalMs": 200},
					"mappings": []any{map[string]any{"column": "c1", "tagId": "tag-1"}},
				},
				map[string]any{
					"id": "task-deadband", "name": "Deadband", "table": "t_db", "enabled": true,
					"trigger":  map[string]any{"mode": "deadband", "tagId": "tag-1", "deadband": 1.0},
					"mappings": []any{map[string]any{"column": "c1", "tagId": "tag-1"}},
				},
				map[string]any{
					"id": "task-edge", "name": "Edge", "table": "t_edge", "enabled": true,
					"trigger":  map[string]any{"mode": "edge", "tagId": "tag-bool", "edge": "rising"},
					"mappings": []any{map[string]any{"column": "c1", "tagId": "tag-1"}},
				},
			},
		},
	}

	server := NewServerWithOptions(cfg, acquisition.NewEngine(nil, nil, nil), SecurityOptions{Storage: writer})
	defer server.Close()

	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		server.taskEngine.sync()
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				server.taskEngine.onSample(acquisition.Sample{TagID: "tag-1", Value: acquisition.NumberValue(float64(id*100 + i))})
				server.taskEngine.onBoolSample(acquisition.Sample{TagID: "tag-bool", Value: acquisition.BoolValue(i%2 == 0)})
			}
		}(g)
	}
	wg.Wait()

	server.taskEngine.close()
	time.Sleep(30 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+8 {
		t.Fatalf("possible goroutine leak across sync/close: before=%d after=%d", before, after)
	}
}

func TestEvalConditionExpr(t *testing.T) {
	vals := map[string]any{"Temp": 85.0, "Pressure": 2.5, "Running": true}
	if !evalConditionExpr("Temp > 80 && Pressure >= 2.5", vals) {
		t.Fatal("expected compound AND condition to be true")
	}
	if evalConditionExpr("Temp > 90 && Pressure >= 2.5", vals) {
		t.Fatal("expected compound AND condition to be false")
	}
	if !evalConditionExpr("Temp > 90 || Running == true", vals) {
		t.Fatal("expected OR condition to be true")
	}
	if tdColumnType("Bool") != "BOOL" || tdColumnType("String") != "NCHAR(256)" || tdColumnType("Float") != "DOUBLE" {
		t.Fatal("unexpected TDengine column types")
	}
}
