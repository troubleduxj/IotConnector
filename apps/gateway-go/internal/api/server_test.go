package api

import (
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
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"golang.org/x/crypto/bcrypt"
)

type writeDriver struct {
	last acquisition.Value
}

func (d *writeDriver) Start(context.Context) error { return nil }
func (d *writeDriver) Stop(context.Context) error  { return nil }
func (d *writeDriver) Read(context.Context, []acquisition.Tag) ([]acquisition.Sample, error) {
	return nil, nil
}
func (d *writeDriver) Write(_ context.Context, _ acquisition.Tag, value acquisition.Value) error {
	d.last = value
	return nil
}
func (d *writeDriver) Test(context.Context, []acquisition.Tag) error { return nil }

func TestWriteTagAcceptsJSONScalar(t *testing.T) {
	driver := &writeDriver{}
	engine := acquisition.NewEngine(
		[]acquisition.Channel{{ID: "ch-1", Enabled: true}},
		[]acquisition.Tag{{ID: "tag-1", ChannelID: "ch-1"}},
		func(_ acquisition.Channel, _ []acquisition.Tag, _ func(acquisition.Sample), _ func(acquisition.ChannelStatus)) acquisition.Driver {
			return driver
		},
	)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop(context.Background())

	server := NewServerWithOptions(config.Config{}, engine, SecurityOptions{AdminToken: testAdminToken})
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, value acquisition.Value)
	}{
		{name: "number", body: `{"value":12.5}`, check: func(t *testing.T, value acquisition.Value) {
			if value.Number == nil || *value.Number != 12.5 {
				t.Fatalf("unexpected number: %#v", value)
			}
		}},
		{name: "boolean", body: `{"value":true}`, check: func(t *testing.T, value acquisition.Value) {
			if value.Bool == nil || !*value.Bool {
				t.Fatalf("unexpected bool: %#v", value)
			}
		}},
		{name: "string", body: `{"value":"RUN"}`, check: func(t *testing.T, value acquisition.Value) {
			if value.String == nil || *value.String != "RUN" {
				t.Fatalf("unexpected string: %#v", value)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/tags/tag-1/write", strings.NewReader(test.body))
			req.Header.Set("Authorization", "Bearer "+testAdminToken)
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, req)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			var response map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response["ok"] != true {
				t.Fatalf("unexpected response: %#v", response)
			}
			test.check(t, driver.last)
		})
	}
}

func TestPrometheusMetricsEndpoint(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: testAdminToken})
	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain; version=0.0.4") {
		t.Fatalf("content type=%q", got)
	}
	body := recorder.Body.String()
	for _, metric := range []string{
		"factorybridge_acquisition_samples_total",
		"factorybridge_acquisition_channels{state=\"offline\"}",
		"factorybridge_acquisition_recoveries_total",
		"factorybridge_acquisition_reconnects_total",
		"factorybridge_storage_dropped_total",
	} {
		if !strings.Contains(body, metric) {
			t.Fatalf("missing metric %q in %s", metric, body)
		}
	}
}

func TestChannelDriverEndpointPersistsGraySwitch(t *testing.T) {
	server := NewServerWithOptions(config.Config{Channels: []domain.Channel{{ID: "bac-1", Protocol: "BACnet/IP", Params: map[string]any{}}}}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: testAdminToken})
	request := httptest.NewRequest(http.MethodGet, "/api/channels/bac-1/driver", nil)
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"driver":"auto"`) {
		t.Fatalf("unexpected initial driver response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodPut, "/api/channels/bac-1/driver", strings.NewReader(`{"driver":"go"}`))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"driver":"go"`) {
		t.Fatalf("unexpected Go switch response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if got := server.cfg().Channels[0].Params["driver"]; got != "bacnet-go" {
		t.Fatalf("stored driver=%v, want bacnet-go", got)
	}

	request = httptest.NewRequest(http.MethodPut, "/api/channels/bac-1/driver", strings.NewReader(`{"driver":"simulation"}`))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || server.cfg().Channels[0].Params["driver"] != "simulation" {
		t.Fatalf("unexpected simulation response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodPut, "/api/channels/bac-1/driver", strings.NewReader(`{"driver":"node"}`))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("deprecated node driver should be rejected with 400, got status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodPut, "/api/channels/bac-1/driver", strings.NewReader(`{"driver":"auto"}`))
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("unexpected auto response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if _, ok := server.cfg().Channels[0].Params["driver"]; ok {
		t.Fatalf("auto switch did not remove explicit driver: %#v", server.cfg().Channels[0].Params)
	}
}

func TestWriteTagRejectsMissingOrStructuredValue(t *testing.T) {
	engine := acquisition.NewEngine(nil, nil, nil)
	server := NewServerWithOptions(config.Config{}, engine, SecurityOptions{AdminToken: testAdminToken})
	for _, body := range []string{`{}`, `{"value":null}`, `{"value":[]}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/tags/tag-1/write", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testAdminToken)
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d", body, recorder.Code)
		}
	}
}

func TestSecurityProtectsSensitiveEndpointsAndAuditsWrites(t *testing.T) {
	driver := &writeDriver{}
	engine := acquisition.NewEngine(
		[]acquisition.Channel{{ID: "ch-1", Enabled: true}},
		[]acquisition.Tag{{ID: "tag-1", ChannelID: "ch-1"}},
		func(_ acquisition.Channel, _ []acquisition.Tag, _ func(acquisition.Sample), _ func(acquisition.ChannelStatus)) acquisition.Driver {
			return driver
		},
	)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Stop(context.Background())

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	server := NewServerWithSecurity(config.Config{}, engine, "secret-token", audit.New(auditPath))
	handler := server.Handler()

	request := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("health status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated channels status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/tags/tag-1/write", strings.NewReader(`{"value":7}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer secret-token")
	request.Header.Set("X-User", "spoofed-admin") // B6：审计不得采信客户端声称的身份
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("authenticated write status=%d body=%s", response.Code, response.Body.String())
	}

	b, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "spoofed-admin") || !strings.Contains(string(b), `"actor":"token:operator"`) || !strings.Contains(string(b), `"action":"tag.write"`) {
		t.Fatalf("audit record missing actor/action: %s", b)
	}
}

func TestCORSAllowlistAndAuthFailureRateLimit(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		Token:         "secret-token",
		CORSOrigins:   []string{"http://localhost:3000"},
		FailureLimit:  2,
		FailureWindow: time.Hour,
	})
	handler := server.Handler()

	request := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	request.Header.Set("Origin", "http://localhost:3000")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Fatalf("missing allowed CORS header: %v", response.Header())
	}
	request = httptest.NewRequest(http.MethodOptions, "/api/channels/demo/driver", nil)
	request.Header.Set("Origin", "http://localhost:3000")
	request.Header.Set("Access-Control-Request-Method", http.MethodPut)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !strings.Contains(response.Header().Get("Access-Control-Allow-Methods"), http.MethodPut) {
		t.Fatalf("PUT preflight not allowed: status=%d headers=%v", response.Code, response.Header())
	}

	request = httptest.NewRequest(http.MethodOptions, "/api/channels", nil)
	request.Header.Set("Origin", "http://evil.example")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("disallowed preflight status=%d", response.Code)
	}

	for attempt := 0; attempt < 3; attempt++ {
		request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
		request.RemoteAddr = "192.0.2.10:1234"
		request.Header.Set("Authorization", "Bearer wrong")
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		want := http.StatusUnauthorized
		if attempt == 2 {
			want = http.StatusTooManyRequests
		}
		if response.Code != want {
			t.Fatalf("attempt=%d status=%d want=%d", attempt, response.Code, want)
		}
	}
}

func TestRBACSeparatesViewerAndOperator(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		ViewerToken:   "viewer-token",
		OperatorToken: "operator-token",
	})
	handler := server.Handler()

	request := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer viewer-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("viewer read status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/tags/tag-1/write", strings.NewReader(`{"value":1}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer viewer-token")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("viewer write status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestPasswordLoginCreatesAndRevokesSession(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		Users: newTestUsers(t, [3]string{"admin", "correct-password", "admin"}),
	})
	handler := server.Handler()

	request := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"correct-password"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", response.Code, response.Body.String())
	}
	var loginResponse struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &loginResponse); err != nil || loginResponse.Token == "" {
		t.Fatalf("invalid login response: %s", response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("session read status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("logout status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session status=%d", response.Code)
	}
}

func TestPasswordLoginAcceptsBcryptHash(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("hashed-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	users := newTestUsers(t)
	if _, err := users.ImportUser(context.Background(), "admin", string(hash), RoleAdmin, false); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{Users: users})
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"hashed-password"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("hash login status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestFirstLoginRequiresPasswordChange(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{
		Users: newTestUsers(t, [3]string{"admin", "!initial-password", "admin"}),
	})
	handler := server.Handler()
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"initial-password"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("first login status=%d body=%s", response.Code, response.Body.String())
	}
	var loginResponse struct {
		Token      string `json:"token"`
		MustChange bool   `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &loginResponse); err != nil || !loginResponse.MustChange {
		t.Fatalf("must-change flag missing: %s", response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("protected endpoint before change status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/auth/password", strings.NewReader(`{"currentPassword":"initial-password","newPassword":"Strong-password-9!"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("password change status=%d body=%s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	request.Header.Set("Authorization", "Bearer "+loginResponse.Token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("protected endpoint after change status=%d", response.Code)
	}
}

func TestFullConfigReflectsChannelMutationsAndRedactsSecrets(t *testing.T) {
	cfg := config.Config{
		Raw: map[string]any{"channels": []any{}, "tags": []any{}},
	}
	server := NewServerWithOptions(cfg, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: testAdminToken})
	defer server.Close()
	handler := server.Handler()

	// Create channel with secret password in params
	req := httptest.NewRequest(http.MethodPost, "/api/channels", strings.NewReader(`{"name":"MQTT-1","protocol":"MQTT / Sparkplug B","host":"127.0.0.1","port":1883,"enabled":true,"pollIntervalMs":1000,"params":{"password":"top-secret-password"}}`))
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("createChannel status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "top-secret-password") {
		t.Fatalf("createChannel leaked plaintext password: %s", rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created channel: %v body=%s", err, rec.Body.String())
	}

	// GET /api/config must immediately reflect the newly created channel and redact password
	req = httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), created.ID) || !strings.Contains(rec.Body.String(), `"passwordSet":true`) {
		t.Fatalf("GET /api/config missing fresh channel or redaction marker: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "top-secret-password") {
		t.Fatalf("GET /api/config leaked password: %s", rec.Body.String())
	}

	// PUT /api/channels/{id} must also redact password in response
	req = httptest.NewRequest(http.MethodPut, "/api/channels/"+created.ID, strings.NewReader(`{"name":"MQTT-1-Updated"}`))
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/channels status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "top-secret-password") {
		t.Fatalf("PUT /api/channels leaked stored password: %s", rec.Body.String())
	}
}

func TestSystemInfoReportsRealCountsAndPort(t *testing.T) {
	cfg := config.Config{
		Raw: map[string]any{
			"recipes": []any{map[string]any{"id": "r1", "name": "R1"}},
			"scripts": []any{map[string]any{"id": "s1", "name": "S1"}, map[string]any{"id": "s2", "name": "S2"}},
		},
	}
	server := NewServerWithOptions(cfg, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: testAdminToken, ListenPort: 18080})
	defer server.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/system/info", nil)
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Port   int `json:"port"`
		Counts struct {
			Recipes int `json:"recipes"`
			Scripts int `json:"scripts"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Port != 18080 || payload.Counts.Recipes != 1 || payload.Counts.Scripts != 2 {
		t.Fatalf("unexpected system info payload: %+v body=%s", payload, rec.Body.String())
	}
}

func TestWriteTagReturnsErrorStatusOnUnknownTag(t *testing.T) {
	server := NewServerWithOptions(config.Config{}, acquisition.NewEngine(nil, nil, nil), SecurityOptions{AdminToken: testAdminToken})
	defer server.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/tags/no-such-tag/write", strings.NewReader(`{"value":123}`))
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusBadGateway {
		t.Fatalf("expected non-200 status for failed write, got %d body=%s", rec.Code, rec.Body.String())
	}
}

const testAdminToken = "test-admin-token"
