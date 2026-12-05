package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

func TestChannelHTTPProbeSecretRedactionAndWebhookIngest(t *testing.T) {
	// 1. Mock external Web API device
	mockDevice := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "dev-key-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"RUN","metrics":{"temp":77.4,"rpm":1800},"sensors":[{"code":"S1","val":3.14}]}`))
	}))
	defer mockDevice.Close()

	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	defer engine.Stop(context.Background())
	srv := NewServerWithOptions(config.Config{}, engine, SecurityOptions{AdminToken: "adm"})
	defer srv.Close()
	handler := srv.Handler()

	doReq := func(tok, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 2. Create HTTP / REST API poll channel -> verify apiKey is redacted as apiKeySet:true
	createPoll, _ := json.Marshal(map[string]any{
		"name": "CNC_WebAPI", "protocol": "HTTP / REST API", "host": "127.0.0.1", "port": 0, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{
			"mode": "poll", "baseUrl": mockDevice.URL, "endpoint": "/api/state", "method": "GET",
			"responseFormat": "json", "authType": "api_key", "apiKey": "dev-key-secret", "apiKeyName": "X-API-Key",
		},
	})
	rec := doReq("adm", "POST", "/api/channels", string(createPoll))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create HTTP poll channel failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "dev-key-secret") || !strings.Contains(rec.Body.String(), `"apiKeySet":true`) {
		t.Fatalf("expected apiKey redacted: %s", rec.Body.String())
	}
	var pollCh struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &pollCh)

	// 3. Test connection
	rec = doReq("adm", "POST", "/api/channels/"+pollCh.ID+"/test", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("HTTP test connection failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Probe endpoint (preserves stored apiKey even when draft sends empty apiKey!)
	rec = doReq("adm", "POST", "/api/channels/"+pollCh.ID+"/http/probe", `{"params":{"apiKey":""}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"$.metrics.temp"`) || !strings.Contains(rec.Body.String(), `"$.sensors[code=S1].val"`) {
		t.Fatalf("HTTP probe failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Create Webhook channel + tag -> test public ingest endpoint with channel-scoped ingestToken
	createHook, _ := json.Marshal(map[string]any{
		"name": "Scanner_Webhook", "protocol": "HTTP / REST API", "host": "127.0.0.1", "port": 80, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{
			"mode": "webhook", "responseFormat": "json", "ingestToken": "hook-tok-555",
		},
	})
	rec = doReq("adm", "POST", "/api/channels", string(createHook))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create webhook channel failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "hook-tok-555") || !strings.Contains(rec.Body.String(), `"ingestTokenSet":true`) {
		t.Fatalf("expected ingestToken redacted: %s", rec.Body.String())
	}
	var hookCh struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &hookCh)

	tagPayload, _ := json.Marshal(map[string]any{
		"channelId": hookCh.ID, "name": "Scanner.Code", "address": "$.code", "dataType": "String", "scale": 1, "offset": 0,
	})
	rec = doReq("adm", "POST", "/api/tags", string(tagPayload))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create webhook tag failed: %d %s", rec.Code, rec.Body.String())
	}
	var hookTag struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &hookTag)

	// Wrong token -> 401
	rec = doReq("bad-tok", "POST", "/api/ingest/http/"+hookCh.ID, `{"code":"BC-9001"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong webhook token, got %d %s", rec.Code, rec.Body.String())
	}

	// Valid channel ingestToken (without admin token!) -> 200 and updates engine snapshot!
	rec = doReq("hook-tok-555", "POST", "/api/ingest/http/"+hookCh.ID, `{"code":"BC-9001"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"acceptedTags":1`) {
		t.Fatalf("expected 200 acceptedTags=1, got %d %s", rec.Code, rec.Body.String())
	}
	if got := engine.SnapshotValue(hookTag.ID); got != "BC-9001" {
		t.Fatalf("expected live snapshot value BC-9001 after webhook push, got %v", got)
	}
}

func TestChannelHTTPPhaseW2AdminWriteGateAndCursorAPI(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		setpoint = 50.0
	)
	mockDev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/state":
			mu.Lock()
			sp := setpoint
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"sp": sp})
		case r.Method == "PUT" && r.URL.Path == "/api/setpoint":
			var body struct {
				Value float64 `json:"value"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			setpoint = body.Value
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockDev.Close()

	gwDB, err := db.OpenPath(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer gwDB.Close()
	users := auth.NewUserStore(gwDB, auth.UserStoreOptions{})
	if _, err := users.CreateUser(ctx, "eng2", "EngPass!23456", auth.RoleEngineer, false); err != nil {
		t.Fatal(err)
	}
	if _, err := users.CreateUser(ctx, "adm2", "AdmPass!23456", auth.RoleAdmin, false); err != nil {
		t.Fatal(err)
	}
	engTok, _, _ := users.Login(ctx, "eng2", "EngPass!23456", "127.0.0.1", "test")
	admTok, _, _ := users.Login(ctx, "adm2", "AdmPass!23456", "127.0.0.1", "test")

	batch := db.NewBatch(gwDB)
	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	defer engine.Stop(ctx)
	srv := NewServerWithOptions(config.Config{}, engine, SecurityOptions{
		Users: users, StateDB: gwDB, State: batch,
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

	// 1. Engineer CANNOT create HTTP channel with writeEnabled=true (403)
	badEng, _ := json.Marshal(map[string]any{
		"name": "EngHTTPWB", "protocol": "HTTP / REST API", "host": "127.0.0.1", "port": 80, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{"mode": "poll", "baseUrl": mockDev.URL, "endpoint": "/api/state", "writeEnabled": true, "writeMethod": "PUT", "writeEndpoint": "/api/setpoint", "writeBodyTemplate": `{"value":{{value}}}`},
	})
	if rec := doReq(engTok, "POST", "/api/channels", string(badEng)); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for engineer enabling HTTP write-back, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Engineer creates read-only HTTP channel (201)
	roCh, _ := json.Marshal(map[string]any{
		"name": "CNC_W2", "protocol": "HTTP / REST API", "host": "127.0.0.1", "port": 80, "enabled": true, "pollIntervalMs": 2000,
		"params": map[string]any{"mode": "poll", "baseUrl": mockDev.URL, "endpoint": "/api/state"},
	})
	rec := doReq(engTok, "POST", "/api/channels", string(roCh))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d %s", rec.Code, rec.Body.String())
	}
	var ch struct{ ID string `json:"id"` }
	_ = json.Unmarshal(rec.Body.Bytes(), &ch)

	// 3. Admin enabling unsafe DELETE writeMethod gets 400
	badAdm, _ := json.Marshal(map[string]any{
		"params": map[string]any{"mode": "poll", "baseUrl": mockDev.URL, "endpoint": "/api/state", "writeEnabled": true, "writeMethod": "DELETE", "writeEndpoint": "/api/setpoint", "writeBodyTemplate": `{"value":{{value}}}`},
	})
	if rec = doReq(admTok, "PUT", "/api/channels/"+ch.ID, string(badAdm)); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for DELETE writeMethod, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Admin enables valid PUT write template (200)
	okAdm, _ := json.Marshal(map[string]any{
		"params": map[string]any{"mode": "poll", "baseUrl": mockDev.URL, "endpoint": "/api/state", "writeEnabled": true, "writeMethod": "PUT", "writeEndpoint": "/api/setpoint", "writeBodyTemplate": `{"value":{{value}}}`},
	})
	if rec = doReq(admTok, "PUT", "/api/channels/"+ch.ID, string(okAdm)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid admin HTTP write-back, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Create tag & execute real write via POST /api/tags/{id}/write
	tagBody, _ := json.Marshal(map[string]any{
		"channelId": ch.ID, "name": "CNC_W2.sp", "address": "$.sp", "dataType": "Float", "scale": 1, "offset": 0,
	})
	rec = doReq(engTok, "POST", "/api/tags", string(tagBody))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tag failed: %d %s", rec.Code, rec.Body.String())
	}
	var tg struct{ ID string `json:"id"` }
	_ = json.Unmarshal(rec.Body.Bytes(), &tg)

	rec = doReq(admTok, "POST", "/api/tags/"+tg.ID+"/write", `{"value":88.5}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("HTTP write via /api/tags/{id}/write failed: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotSP := setpoint
	mu.Unlock()
	if gotSP != 88.5 {
		t.Fatalf("expected mock device setpoint=88.5, got %v", gotSP)
	}

	// 6. Cursor calibrate & GET
	rec = doReq(admTok, "POST", "/api/channels/"+ch.ID+"/http/cursor/reset", `{"cursor":"cursor-99"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /http/cursor/reset failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(engTok, "GET", "/api/channels/"+ch.ID+"/http/cursor", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cursor":"cursor-99"`) || !strings.Contains(rec.Body.String(), `"hasCursor":true`) {
		t.Fatalf("GET /http/cursor failed: %d %s", rec.Code, rec.Body.String())
	}
}
