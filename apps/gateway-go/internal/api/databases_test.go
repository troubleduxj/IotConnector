package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

func TestDatabasesCRUDTestSecretsAndOutbox(t *testing.T) {
	database, err := db.OpenPath(context.Background(), t.TempDir()+"/gateway.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	batch := db.NewBatch(database)

	var seenAuth string
	tdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		q := strings.ToUpper(strings.TrimSpace(string(body)))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(q, "SELECT SERVER_VERSION"):
			_, _ = w.Write([]byte(`{"code":0,"head":["server_version()"],"data":[["3.3.0"]]}`))
		case q == "SHOW DATABASES":
			_, _ = w.Write([]byte(`{"code":0,"head":["name","keep"],"data":[["factory_bridge","365d"]]}`))
		case strings.HasPrefix(q, "SHOW ") && strings.HasSuffix(q, ".STABLES"):
			_, _ = w.Write([]byte(`{"code":0,"head":["stable_name","tables"],"data":[["st_factory_equipment",2]]}`))
		case strings.HasPrefix(q, "SHOW ") && strings.HasSuffix(q, ".TABLES"):
			_, _ = w.Write([]byte(`{"code":0,"head":["table_name"],"data":[["tb_1"]]}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":[]}`))
		}
	}))
	defer tdSrv.Close()

	srv := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		AdminToken: "adm",
		StateDB:    database,
		State:      batch,
	})
	defer srv.Close()
	handler := srv.Handler()

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer adm")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Drivers list includes tdengine, sqlite, plus Stage 2 planned influxdb2 & iotdb
	rec := doReq("GET", "/api/databases/drivers", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tdengine"`) || !strings.Contains(rec.Body.String(), `"influxdb2"`) {
		t.Fatalf("unexpected drivers response: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Initial list contains built-in local-sqlite
	rec = doReq("GET", "/api/databases", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), storage.LocalSQLiteSinkID) {
		t.Fatalf("expected local-sqlite in initial list: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Create TDengine sink with secret password
	createBody := `{"id":"td_main","name":"Main TD","driver":"tdengine","enabled":true,"params":{"url":"` + tdSrv.URL + `","user":"root","password":"top-secret-pw","database":"factory_bridge","superTable":"st_factory_equipment","keepDays":365},"routing":{"mode":"all","writeAlarms":true,"isPrimaryReader":true}}`
	rec = doReq("POST", "/api/databases", createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "top-secret-pw") || !strings.Contains(rec.Body.String(), `"passwordSet":true`) {
		t.Fatalf("password must be redacted with passwordSet=true: %s", rec.Body.String())
	}

	// 4. Update with empty password must preserve existing secret
	rec = doReq("PUT", "/api/databases/td_main", `{"name":"Main TD Updated","params":{"url":"`+tdSrv.URL+`","user":"root","password":"","database":"factory_bridge"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Test connection uses preserved password
	rec = doReq("POST", "/api/databases/td_main/test", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("test failed: %d %s", rec.Code, rec.Body.String())
	}
	if seenAuth == "" {
		t.Fatal("expected Authorization header sent to TDengine")
	}

	// 6. Inspect schema & update retention
	rec = doReq("GET", "/api/databases/td_main/schema", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"retentionDays":365`) {
		t.Fatalf("schema inspect failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("PUT", "/api/databases/td_main/retention", `{"keepDays":90}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("retention update failed: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Outbox inspect, flush, purge validation
	rec = doReq("GET", "/api/databases/td_main/outbox", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("outbox get failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("POST", "/api/databases/td_main/outbox/purge", `{"confirm":"WRONG"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong purge confirm, got %d", rec.Code)
	}
	rec = doReq("POST", "/api/databases/td_main/outbox/purge", `{"confirm":"PURGE"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for PURGE, got %d %s", rec.Code, rec.Body.String())
	}

	// 8. Reference guard on delete when bound to a storage task
	_ = doReq("POST", "/api/storage-tasks", `{"name":"T1","tableName":"snap1","targetSinkIds":["td_main"],"trigger":{"mode":"cycle","intervalMs":5000},"mappings":[]}`)
	rec = doReq("DELETE", "/api/databases/td_main", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 when referenced by storage task, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("DELETE", "/api/databases/td_main?force=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on force delete, got %d %s", rec.Code, rec.Body.String())
	}

	// Verify local-sqlite cannot be deleted
	rec = doReq("DELETE", "/api/databases/"+storage.LocalSQLiteSinkID, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting local-sqlite, got %d", rec.Code)
	}

	// Verify /api/databases summary is well-formed JSON
	rec = doReq("GET", "/api/databases", "")
	var listResp struct {
		OK    bool             `json:"ok"`
		Sinks []map[string]any `json:"sinks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || !listResp.OK || len(listResp.Sinks) != 1 {
		t.Fatalf("unexpected final list: %s", rec.Body.String())
	}

	// 9. Stage 2 drivers: create InfluxDB v2 (token write-only redaction) & Apache IoTDB
	influxBody := `{"id":"influx_plant","name":"Plant InfluxDB","driver":"influxdb2","enabled":false,"params":{"url":"http://127.0.0.1:8086","org":"factory","bucket":"factory_bridge","token":"secret-influx-tok"},"routing":{"mode":"all","writeAlarms":true}}`
	rec = doReq("POST", "/api/databases", influxBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create influxdb2 failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-influx-tok") || !strings.Contains(rec.Body.String(), `"tokenSet":true`) {
		t.Fatalf("influx token must be redacted with tokenSet=true: %s", rec.Body.String())
	}

	iotdbBody := `{"id":"iotdb_edge","name":"Edge IoTDB","driver":"iotdb","enabled":false,"params":{"url":"http://127.0.0.1:18080","user":"root","password":"secret-iotdb-pw","database":"factory_bridge"},"routing":{"mode":"rules_only","writeAlarms":false}}`
	rec = doReq("POST", "/api/databases", iotdbBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create iotdb failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-iotdb-pw") || !strings.Contains(rec.Body.String(), `"passwordSet":true`) {
		t.Fatalf("iotdb password must be redacted with passwordSet=true: %s", rec.Body.String())
	}

	// 10. Stage 3 Read-Only Query Explorer: valid SQLite SELECT passes; sensitive table & write SQL blocked
	rec = doReq("POST", "/api/databases/"+storage.LocalSQLiteSinkID+"/query", `{"query":"SELECT COUNT(*) AS cnt FROM history_points","maxRows":50}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"columns":["cnt"]`) {
		t.Fatalf("expected sqlite read-only query 200, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("POST", "/api/databases/"+storage.LocalSQLiteSinkID+"/query", `{"query":"SELECT * FROM users"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking sensitive users table, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq("POST", "/api/databases/"+storage.LocalSQLiteSinkID+"/query", `{"query":"DROP TABLE history_points"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking DROP TABLE, got %d %s", rec.Code, rec.Body.String())
	}

	// 11. Config backup/restore redacts database secrets & reports secretsMissing on fresh gateway
	rec = doReq("GET", "/api/system/config-backup", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("config backup failed: %d %s", rec.Code, rec.Body.String())
	}
	backupRaw := rec.Body.String()
	if strings.Contains(backupRaw, "secret-influx-tok") || strings.Contains(backupRaw, "secret-iotdb-pw") {
		t.Fatalf("config backup leaked database credentials: %s", backupRaw)
	}
	if !strings.Contains(backupRaw, `"tokenSet":true`) || !strings.Contains(backupRaw, `"passwordSet":true`) {
		t.Fatalf("config backup missing database secret flags: %s", backupRaw)
	}
	// Restore onto a brand-new server with empty config → secretsMissing lists both DB credentials
	freshSrv := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: "adm"})
	defer freshSrv.Close()
	reqRestore := httptest.NewRequest("POST", "/api/system/config-restore", strings.NewReader(backupRaw))
	reqRestore.Header.Set("Authorization", "Bearer adm")
	reqRestore.Header.Set("Content-Type", "application/json")
	recRestore := httptest.NewRecorder()
	freshSrv.Handler().ServeHTTP(recRestore, reqRestore)
	if recRestore.Code != http.StatusOK ||
		!strings.Contains(recRestore.Body.String(), "databases[influx_plant].params.token") ||
		!strings.Contains(recRestore.Body.String(), "databases[iotdb_edge].params.password") {
		t.Fatalf("expected secretsMissing to report both DB credentials, got %d %s", recRestore.Code, recRestore.Body.String())
	}
}
