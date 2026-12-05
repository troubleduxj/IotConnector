package acquisition

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPSSRFGuardAndHeaderSanitization(t *testing.T) {
	blocked := []string{
		"",
		"ftp://10.0.0.1/data",
		"file:///etc/passwd",
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
		"http://metadata.google.internal/computeMetadata/v1/",
	}
	for _, u := range blocked {
		if _, err := ValidateHTTPTargetURL(u); err == nil {
			t.Fatalf("expected SSRF guard to block %q", u)
		}
	}
	allowed := []string{
		"http://192.168.1.50:8080/api/status",
		"https://10.0.0.25/v1/telemetry",
		"http://127.0.0.1:19000/metrics",
	}
	for _, u := range allowed {
		if _, err := ValidateHTTPTargetURL(u); err != nil {
			t.Fatalf("expected valid LAN URL %q to be allowed, got %v", u, err)
		}
	}

	h := http.Header{}
	h.Set("Authorization", "Bearer super-secret-token")
	h.Set("X-API-Key", "my-key-999")
	h.Set("Accept", "application/json")
	formatted := formatSanitizedHTTPRequest("GET", "http://192.168.1.10/api?api_key=leak123&line=1", h, "")
	if strings.Contains(formatted, "super-secret-token") || strings.Contains(formatted, "my-key-999") || strings.Contains(formatted, "leak123") {
		t.Fatalf("sensitive credential leaked in frame log: %s", formatted)
	}
	if !strings.Contains(formatted, "Authorization: ***") || !strings.Contains(formatted, "Accept: application/json") {
		t.Fatalf("expected masked Authorization header and preserved Accept header, got: %s", formatted)
	}
}

func TestHTTPPollMultiEndpointLoginTokenRefreshXMLRegexAndProbe(t *testing.T) {
	var (
		statusCalls atomic.Int32
		powerCalls  atomic.Int32
		loginCalls  atomic.Int32
		validToken  atomic.Value
	)
	validToken.Store("tok-v1")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			n := loginCalls.Add(1)
			tok := "tok-v1"
			if n >= 2 {
				tok = "tok-v2"
				validToken.Store(tok)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"accessToken": tok}})
		case "/api/status":
			want := "Bearer " + validToken.Load().(string)
			if r.Header.Get("Authorization") != want {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"expired"}`))
				return
			}
			statusCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"timestamp": "` + time.Now().UTC().Format(time.RFC3339) + `",
				"device": {"temperature": 84.25, "running": true},
				"items": [
					{"code": "P1", "val": 4.18, "unit": "bar"},
					{"code": "V1", "val": 229.6, "unit": "V"}
				]
			}`))
		case "/api/power":
			powerCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kw": 12.8}`))
		case "/api/xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<DeviceStatus><Sensor code="A1" value="55.5"/><AlarmCount>2</AlarmCount></DeviceStatus>`))
		case "/metrics":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("# HELP motor_rpm speed\nmotor_rpm 1450.5\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	ch := Channel{
		ID:       "ch-http-1",
		Protocol: ProtocolHTTPREST,
		Enabled:  true,
		Params: map[string]any{
			"mode":           "poll",
			"baseUrl":        srv.URL,
			"endpoint":       "/api/status",
			"method":         "GET",
			"responseFormat": "json",
			"authType":       "login_token",
			"username":       "edge",
			"password":       "secret",
			"loginUrl":       "/api/login",
			"loginTokenPath": "$.data.accessToken",
			"timestampPath":  "$.timestamp",
			"staleTimeoutSec": 60,
		},
	}
	tags := []Tag{
		{ID: "t-temp", ChannelID: ch.ID, Name: "Temp", Address: "$.device.temperature", DataType: "Float", Scale: 1},
		{ID: "t-run", ChannelID: ch.ID, Name: "Run", Address: "$.device.running", DataType: "Bool"},
		{ID: "t-p1", ChannelID: ch.ID, Name: "Press", Address: "$.items[code=P1].val", DataType: "Float", Scale: 1},
		{ID: "t-v1", ChannelID: ch.ID, Name: "Volt", Address: "$.items[code=V1].val", DataType: "Float", Scale: 1},
		{ID: "t-kw", ChannelID: ch.ID, Name: "KW", Address: "/api/power#$.kw", DataType: "Float", Scale: 1},
		{ID: "t-xml-cnt", ChannelID: ch.ID, Name: "XmlCnt", Address: "/api/xml#xml:DeviceStatus/AlarmCount", DataType: "Int32", Scale: 1},
		{ID: "t-xml-attr", ChannelID: ch.ID, Name: "XmlVal", Address: "/api/xml#xml:DeviceStatus/Sensor@value", DataType: "Float", Scale: 1},
		{ID: "t-rpm", ChannelID: ch.ID, Name: "RPM", Address: `/metrics#regex:motor_rpm\s+([0-9.]+)`, DataType: "Float", Scale: 1},
	}

	ClearFrames(ch.ID)
	drv := newHTTPDriver(ch, tags, func(Sample) {}, func(ChannelStatus) {}).(*httpDriver)
	defer drv.Stop(ctx)

	// 1. First Read: login once, 4 tags on /api/status merged into 1 HTTP call!
	samples, err := drv.Read(ctx, tags)
	if err != nil {
		t.Fatalf("first Read failed: %v", err)
	}
	if statusCalls.Load() != 1 || powerCalls.Load() != 1 || loginCalls.Load() != 1 {
		t.Fatalf("expected batched calls status=1 power=1 login=1, got status=%d power=%d login=%d", statusCalls.Load(), powerCalls.Load(), loginCalls.Load())
	}
	byID := map[string]Sample{}
	for _, s := range samples {
		byID[s.TagID] = s
	}
	if *byID["t-temp"].Value.Number != 84.25 || !*byID["t-run"].Value.Bool || *byID["t-p1"].Value.Number != 4.18 || *byID["t-v1"].Value.Number != 229.6 || *byID["t-kw"].Value.Number != 12.8 || *byID["t-xml-cnt"].Value.Number != 2 || *byID["t-xml-attr"].Value.Number != 55.5 || *byID["t-rpm"].Value.Number != 1450.5 {
		t.Fatalf("unexpected extracted samples: %+v", byID)
	}

	// 2. Simulate token expiry on server -> driver receives 401, auto-relogins (tok-v2) and succeeds transparently!
	validToken.Store("tok-v2")
	samples2, err := drv.Read(ctx, tags[:1])
	if err != nil || len(samples2) != 1 || *samples2[0].Value.Number != 84.25 || loginCalls.Load() != 2 {
		t.Fatalf("expected auto re-login on 401, samples=%+v loginCalls=%d err=%v", samples2, loginCalls.Load(), err)
	}

	// 3. Verify plaintext HTTP diagnostic frames captured WITHOUT leaking Bearer token
	frames := Frames(ch.ID, 20, "")
	if len(frames) == 0 {
		t.Fatalf("expected captured HTTP frames")
	}
	for _, f := range frames {
		if strings.Contains(f.Note, "tok-v1") || strings.Contains(f.Note, "tok-v2") {
			t.Fatalf("token leaked into frame note: %+v", f)
		}
	}

	// 4. ProbeHTTPChannel discovers nested + smart array-filter paths ($.items[code=P1].val)
	probe, err := ProbeHTTPChannel(ctx, ch, "/api/status")
	if err != nil || probe.StatusCode != 200 {
		t.Fatalf("ProbeHTTPChannel failed: %+v err=%v", probe, err)
	}
	foundSmartFilter := false
	for _, f := range probe.Fields {
		if f.SuggestedAddress == "$.items[code=P1].val" && f.SuggestedDataType == "Float" {
			foundSmartFilter = true
		}
	}
	if !foundSmartFilter {
		t.Fatalf("expected smart array filter path $.items[code=P1].val in probe fields, got %+v", probe.Fields)
	}

	// 5. Phase W1 Write is read-only
	if err := drv.Write(ctx, tags[0], NumberValue(1)); err == nil {
		t.Fatalf("expected Write() blocked in Phase W1")
	}
}

func TestHTTPWebhookIngestAndAuth(t *testing.T) {
	ctx := context.Background()
	ch := Channel{
		ID:       "ch-http-hook",
		Protocol: ProtocolHTTPREST,
		Enabled:  true,
		Params: map[string]any{
			"mode":           "webhook",
			"responseFormat": "json",
			"ingestToken":    "hook-secret-789",
		},
	}
	tags := []Tag{
		{ID: "wh-sn", ChannelID: ch.ID, Name: "Barcode", Address: "$.barcode", DataType: "String"},
		{ID: "wh-ok", ChannelID: ch.ID, Name: "Pass", Address: "$.result.ok", DataType: "Bool"},
	}

	var (
		mu       sync.Mutex
		received []Sample
	)
	drv := newHTTPDriver(ch, tags, func(s Sample) {
		mu.Lock()
		received = append(received, s)
		mu.Unlock()
	}, func(ChannelStatus) {})
	if err := drv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer drv.Stop(ctx)

	// Wrong token rejected with 401
	if _, status, err := IngestHTTPWebhook(ctx, ch.ID, "wrong", []byte(`{"barcode":"SN-01","result":{"ok":true}}`), "application/json"); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong ingest token, got status=%d err=%v", status, err)
	}

	// Valid token accepted and published
	n, status, err := IngestHTTPWebhook(ctx, ch.ID, "hook-secret-789", []byte(`{"barcode":"SN-01","result":{"ok":true}}`), "application/json")
	if err != nil || status != http.StatusOK || n != 2 {
		t.Fatalf("expected 200 with 2 tags, got n=%d status=%d err=%v", n, status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 || *received[0].Value.String != "SN-01" || !*received[1].Value.Bool {
		t.Fatalf("unexpected webhook samples: %+v", received)
	}
}

func TestHTTPPhaseW2WriteBackGuardPaginationAndCursorPersistence(t *testing.T) {
	// 1. Guard allow & block cases
	if err := ValidateHTTPWriteConfig("PUT", "/api/setpoints/{{address}}", `{"tag":{{tag}},"value":{{value}},"ts":{{ts}}}`); err != nil {
		t.Fatalf("expected valid PUT write config, got %v", err)
	}
	if err := ValidateHTTPWriteConfig("POST", "/api/cmd?val={{value}}", ""); err != nil {
		t.Fatalf("expected valid query-only write config, got %v", err)
	}
	blocked := []struct{ m, ep, body string }{
		{"DELETE", "/api/cmd", `{"value":{{value}}}`},
		{"GET", "/api/cmd?val={{value}}", ""},
		{"POST", "", `{"value":{{value}}}`},
		{"POST", "http://169.254.169.254/latest", `{"value":{{value}}}`},
		{"POST", "/api/cmd", `{"tag":{{tag}}}`}, // missing {{value}}
		{"POST", "/api/cmd", `{"value":{{value}},"x":{{evil}}}`},
		{"POST", "/api/cmd", `{not valid json {{value}}}`},
	}
	for _, b := range blocked {
		if err := ValidateHTTPWriteConfig(b.m, b.ep, b.body); err == nil {
			t.Fatalf("expected invalid write config %+v to be blocked", b)
		}
	}

	// Verify JSON injection safety on string values containing quotes
	_, _, compiledBody, err := CompileHTTPWriteRequest(
		"POST", "/api/cmd", `{"tag":{{tag}},"value":"{{value}}"}`,
		Tag{Name: "CNC.Mode", Address: "$.mode"},
		StringValue(`AUTO","injected":true`),
		time.Unix(1700000000, 0).UTC(),
	)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(compiledBody), &parsed); err != nil || len(parsed) != 2 || parsed["value"] != `AUTO","injected":true` {
		t.Fatalf("JSON injection escaping failed: %s parsed=%+v err=%v", compiledBody, parsed, err)
	}

	// 2. Live mock server: paginated incremental stream + PUT write-back with 401 re-login
	var (
		mu         sync.Mutex
		setpoint   = 70.0
		loginCount atomic.Int32
		tokenNow   atomic.Value
	)
	tokenNow.Store("t1")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			n := loginCount.Add(1)
			tok := "t1"
			if n >= 2 {
				tok = "t2"
				tokenNow.Store(tok)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": tok})
		case "/api/events":
			since := r.URL.Query().Get("since")
			w.Header().Set("Content-Type", "application/json")
			switch since {
			case "":
				_, _ = w.Write([]byte(`{"items":[{"id":1,"val":10.5},{"id":2,"val":20.5}],"nextCursor":"2"}`))
			case "2":
				_, _ = w.Write([]byte(`{"items":[{"id":3,"val":30.5}],"nextCursor":"3"}`))
			default:
				_, _ = w.Write([]byte(`{"items":[],"nextCursor":"3"}`))
			}
		case "/api/setpoint":
			if r.Method != "PUT" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+tokenNow.Load().(string) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var payload struct {
				Tag   string  `json:"tag"`
				Key   string  `json:"key"`
				Value float64 `json:"value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			setpoint = payload.Value
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store := &memCursorStore{}
	SetHTTPCursorStore(store)
	defer SetHTTPCursorStore(nil)

	ctx := context.Background()
	ch := Channel{
		ID: "ch-http-w2", Protocol: ProtocolHTTPREST, Enabled: true,
		Params: map[string]any{
			"mode": "poll", "baseUrl": srv.URL, "endpoint": "/api/events?since={{cursor}}", "method": "GET",
			"responseFormat": "json", "recordsPath": "$.items", "cursorPath": "$.nextCursor", "maxPages": 5,
			"authType": "login_token", "username": "u", "password": "p", "loginUrl": "/api/login", "loginTokenPath": "$.token",
			"writeEnabled": true, "writeMethod": "PUT", "writeEndpoint": "/api/setpoint",
			"writeBodyTemplate": `{"tag":{{tag}},"key":{{address}},"value":{{value}}}`,
		},
	}
	tags := []Tag{{ID: "t-ev", ChannelID: ch.ID, Name: "Line.Val", Address: "$.val", DataType: "Float", Scale: 1}}
	ClearFrames(ch.ID)
	drv := newHTTPDriver(ch, tags, func(Sample) {}, func(ChannelStatus) {})
	defer drv.Stop(ctx)

	// Paginated incremental Read pulls page 1 (2 items) + page 2 (1 item) -> 3 samples & cursor persisted = "3"!
	samples, err := drv.Read(ctx, tags)
	if err != nil || len(samples) != 3 || *samples[0].Value.Number != 10.5 || *samples[2].Value.Number != 30.5 {
		t.Fatalf("expected 3 paginated samples [10.5, 20.5, 30.5], got %+v err=%v", samples, err)
	}
	if cur, ok := store.GetCursor(ctx, ch.ID); !ok || cur != "3" {
		t.Fatalf("expected persisted http cursor=3, got %q ok=%v", cur, ok)
	}
	// Simulated restart resumes from cursor "3" -> 0 duplicate records
	drv2 := newHTTPDriver(ch, tags, func(Sample) {}, func(ChannelStatus) {})
	defer drv2.Stop(ctx)
	samples2, err := drv2.Read(ctx, tags)
	if err != nil || len(samples2) != 0 {
		t.Fatalf("expected 0 duplicate samples after restart, got %+v err=%v", samples2, err)
	}

	// Controlled Write with expired token forces 401 re-login & updates setpoint to 98.6!
	tokenNow.Store("t2")
	if err := drv.Write(ctx, tags[0], NumberValue(98.6)); err != nil {
		t.Fatalf("HTTP controlled Write failed: %v", err)
	}
	mu.Lock()
	gotSP := setpoint
	mu.Unlock()
	if gotSP != 98.6 {
		t.Fatalf("expected setpoint=98.6 after HTTP Write, got %v", gotSP)
	}
	frames := Frames(ch.ID, 20, "")
	foundWriteOK := false
	for _, f := range frames {
		if strings.Contains(f.Note, "HTTP WRITE (Line.Val) OK 200") {
			foundWriteOK = true
		}
	}
	if !foundWriteOK {
		t.Fatalf("expected HTTP WRITE frame note, got %+v", frames)
	}
}
