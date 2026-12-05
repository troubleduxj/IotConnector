package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

func TestChannelRDBIntrospectCursorAndSecretRedaction(t *testing.T) {
	// 1. Create a mock external device SQLite DB
	devPath := filepath.Join(t.TempDir(), "aoi_machine.db")
	devDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(devPath))
	if err != nil {
		t.Fatal(err)
	}
	defer devDB.Close()
	if _, err := devDB.Exec(`CREATE TABLE aoi_metrics (id INTEGER PRIMARY KEY, temp REAL, pass INTEGER, sn TEXT); INSERT INTO aoi_metrics VALUES (1, 68.5, 1, 'SN-100');`); err != nil {
		t.Fatal(err)
	}

	// 2. Open gateway state DB & API server
	gwDB, err := db.OpenPath(context.Background(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer gwDB.Close()
	batch := db.NewBatch(gwDB)
	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	defer engine.Stop(context.Background())
	srv := NewServerWithOptions(config.Config{}, engine, SecurityOptions{
		AdminToken: "adm",
		StateDB:    gwDB,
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

	// 3. Create SQL / RDB channel with SQLite file path & secret password
	createPayload, _ := json.Marshal(map[string]any{
		"name":           "AOI_Machine_DB",
		"protocol":       "SQL / RDB",
		"host":           "127.0.0.1",
		"port":           0,
		"enabled":        true,
		"pollIntervalMs": 2000,
		"params": map[string]any{
			"dbEngine":      "sqlite",
			"filePath":      devPath,
			"password":      "rdb-secret-xyz",
			"queryMode":     "latest_row",
			"table":         "aoi_metrics",
			"orderByColumn": "id",
		},
	})
	rec := doReq("POST", "/api/channels", string(createPayload))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create RDB channel failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "rdb-secret-xyz") || !strings.Contains(rec.Body.String(), `"passwordSet":true`) {
		t.Fatalf("expected password redacted on RDB channel: %s", rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// 4. Test connection
	rec = doReq("POST", "/api/channels/"+created.ID+"/test", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("RDB channel test failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Introspect tables
	rec = doReq("POST", "/api/channels/"+created.ID+"/rdb/introspect", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"aoi_metrics"`) {
		t.Fatalf("RDB introspect tables failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Introspect table columns & preview
	rec = doReq("POST", "/api/channels/"+created.ID+"/rdb/introspect", `{"table":"aoi_metrics"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"suggestedAddress":"col:temp"`) || !strings.Contains(rec.Body.String(), `"SN-100"`) {
		t.Fatalf("RDB introspect columns failed: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Reset cursor
	rec = doReq("POST", "/api/channels/"+created.ID+"/rdb/cursor/reset", `{"cursor":"10"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("RDB cursor reset failed: %d %s", rec.Code, rec.Body.String())
	}
	store := &sqliteRDBCursorStore{db: gwDB}
	if got, ok := store.GetCursor(context.Background(), created.ID); !ok || got != "10" {
		t.Fatalf("expected cursor=10 in kv table, got %q ok=%v", got, ok)
	}

	// 8. GET cursor endpoint returns persisted watermark
	rec = doReq("GET", "/api/channels/"+created.ID+"/rdb/cursor", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cursor":"10"`) || !strings.Contains(rec.Body.String(), `"hasCursor":true`) {
		t.Fatalf("GET RDB cursor failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChannelRDBPhaseR2AdminWriteGateAndWriteBack(t *testing.T) {
	ctx := context.Background()
	devPath := filepath.Join(t.TempDir(), "aoi_write.db")
	devDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(devPath))
	if err != nil {
		t.Fatal(err)
	}
	defer devDB.Close()
	if _, err := devDB.Exec(`CREATE TABLE aoi_metrics (id INTEGER PRIMARY KEY, temp REAL); INSERT INTO aoi_metrics VALUES (1, 68.5);`); err != nil {
		t.Fatal(err)
	}

	gwDB, err := db.OpenPath(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer gwDB.Close()
	users := auth.NewUserStore(gwDB, auth.UserStoreOptions{})
	if _, err := users.CreateUser(ctx, "eng1", "EngPass!23456", auth.RoleEngineer, false); err != nil {
		t.Fatal(err)
	}
	if _, err := users.CreateUser(ctx, "adm1", "AdmPass!23456", auth.RoleAdmin, false); err != nil {
		t.Fatal(err)
	}
	engTok, _, err := users.Login(ctx, "eng1", "EngPass!23456", "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	admTok, _, err := users.Login(ctx, "adm1", "AdmPass!23456", "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}

	batch := db.NewBatch(gwDB)
	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	defer engine.Stop(context.Background())
	srv := NewServerWithOptions(config.Config{}, engine, SecurityOptions{
		Users:   users,
		StateDB: gwDB,
		State:   batch,
	})
	defer srv.Close()
	handler := srv.Handler()

	doReq := func(tok, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Engineer CANNOT create an RDB channel with writeEnabled=true (403)
	badEngCreate, _ := json.Marshal(map[string]any{
		"name": "EngWriteAttempt", "protocol": "SQL / RDB", "host": "127.0.0.1", "port": 1, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{"dbEngine": "sqlite", "filePath": devPath, "writeEnabled": true, "writeSqlTemplate": "UPDATE aoi_metrics SET temp = {{value}} WHERE id = 1"},
	})
	rec := doReq(engTok, "POST", "/api/channels", string(badEngCreate))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when engineer enables RDB write-back, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Engineer CAN create read-only RDB channel (201)
	roCreate, _ := json.Marshal(map[string]any{
		"name": "AOI_WB", "protocol": "SQL / RDB", "host": "127.0.0.1", "port": 1, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{"dbEngine": "sqlite", "filePath": devPath, "queryMode": "latest_row", "table": "aoi_metrics", "orderByColumn": "id"},
	})
	rec = doReq(engTok, "POST", "/api/channels", string(roCreate))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for read-only RDB create, got %d %s", rec.Code, rec.Body.String())
	}
	var ch struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ch)

	// 3. Engineer CANNOT toggle writeEnabled=true on update (403)
	rec = doReq(engTok, "PUT", "/api/channels/"+ch.ID, `{"params":{"dbEngine":"sqlite","filePath":"`+filepath.ToSlash(devPath)+`","writeEnabled":true,"writeSqlTemplate":"UPDATE aoi_metrics SET temp = {{value}} WHERE id = 1"}}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when engineer enables write-back via PUT, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Admin enabling writeEnabled with unsafe template (missing WHERE) gets 400
	unsafePatch, _ := json.Marshal(map[string]any{
		"params": map[string]any{
			"dbEngine": "sqlite", "filePath": devPath, "queryMode": "latest_row", "table": "aoi_metrics", "orderByColumn": "id",
			"writeEnabled": true, "writeSqlTemplate": "UPDATE aoi_metrics SET temp = {{value}}",
		},
	})
	rec = doReq(admTok, "PUT", "/api/channels/"+ch.ID, string(unsafePatch))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe UPDATE without WHERE, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Admin enables valid parameterized write template (200)
	safePatch, _ := json.Marshal(map[string]any{
		"params": map[string]any{
			"dbEngine": "sqlite", "filePath": devPath, "queryMode": "latest_row", "table": "aoi_metrics", "orderByColumn": "id",
			"writeEnabled": true, "writeSqlTemplate": "UPDATE aoi_metrics SET temp = {{value}} WHERE id = 1",
		},
	})
	rec = doReq(admTok, "PUT", "/api/channels/"+ch.ID, string(safePatch))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when admin enables valid write template, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. Create tag and execute real write via POST /api/tags/{tagID}/write
	tagPayload, _ := json.Marshal(map[string]any{
		"channelId": ch.ID, "name": "AOI_WB.temp", "address": "col:temp", "dataType": "Float", "scale": 1, "offset": 0,
	})
	rec = doReq(engTok, "POST", "/api/tags", string(tagPayload))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tag failed: %d %s", rec.Code, rec.Body.String())
	}
	var tg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tg)

	rec = doReq(admTok, "POST", "/api/tags/"+tg.ID+"/write", `{"value":91.25}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("RDB tag write via API failed: %d %s", rec.Code, rec.Body.String())
	}
	var gotTemp float64
	if err := devDB.QueryRow(`SELECT temp FROM aoi_metrics WHERE id = 1`).Scan(&gotTemp); err != nil {
		t.Fatal(err)
	}
	if gotTemp != 91.25 {
		t.Fatalf("expected SQLite temp=91.25 after API write-back, got %v", gotTemp)
	}
}
