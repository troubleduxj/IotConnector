package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestUnifiedWriteBoundsAcrossRESTAndRecipes(t *testing.T) {
	ctx := context.Background()
	engMin, engMax := 10.0, 90.0
	cfg := config.Config{
		Channels: []domain.Channel{
			{ID: "ch-1", Name: "Sim", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: 502, Enabled: true, PollIntervalMs: 500, Params: map[string]any{"driver": "simulation"}},
		},
		Tags: []domain.Tag{
			{ID: "tag-sp", ChannelID: "ch-1", Name: "Boiler.SP", Address: "40001", DataType: "Float", Scale: 1, EngMin: &engMin, EngMax: &engMax},
		},
	}
	engine := acquisition.NewEngine(nil, nil, acquisition.NewFactory())
	_, _ = engine.Apply(ctx, engineChannels(cfg), engineTags(cfg))
	defer func() { _ = engine.Stop(ctx) }()

	srv := NewServerWithOptions(cfg, engine, SecurityOptions{OperatorToken: "tok-op", AdminToken: "tok-admin"})
	handler := srv.Handler()

	// 1. Out-of-bounds REST write rejected with 400.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/tags/tag-sp/write", strings.NewReader(`{"value":120}`))
	reqBad.Header.Set("Content-Type", "application/json")
	reqBad.Header.Set("Authorization", "Bearer tok-op")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest || !strings.Contains(recBad.Body.String(), "engMax") {
		t.Fatalf("expected 400 engMax rejection, got %d: %s", recBad.Code, recBad.Body.String())
	}

	// 2. Below engMin rejected with 400.
	reqLow := httptest.NewRequest(http.MethodPost, "/api/tags/tag-sp/write", strings.NewReader(`{"value":5}`))
	reqLow.Header.Set("Content-Type", "application/json")
	reqLow.Header.Set("Authorization", "Bearer tok-op")
	recLow := httptest.NewRecorder()
	handler.ServeHTTP(recLow, reqLow)
	if recLow.Code != http.StatusBadRequest || !strings.Contains(recLow.Body.String(), "engMin") {
		t.Fatalf("expected 400 engMin rejection, got %d: %s", recLow.Code, recLow.Body.String())
	}

	// 3. In-bounds write succeeds (200).
	reqOK := httptest.NewRequest(http.MethodPost, "/api/tags/tag-sp/write", strings.NewReader(`{"value":50}`))
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set("Authorization", "Bearer tok-op")
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for in-bounds write, got %d: %s", recOK.Code, recOK.Body.String())
	}

	// 4. Non-bypassable safety floor: out-of-bounds remains rejected with 400.
	reqStillBad := httptest.NewRequest(http.MethodPost, "/api/tags/tag-sp/write", strings.NewReader(`{"value":120,"force":true}`))
	reqStillBad.Header.Set("Content-Type", "application/json")
	reqStillBad.Header.Set("Authorization", "Bearer tok-op")
	recStillBad := httptest.NewRecorder()
	handler.ServeHTTP(recStillBad, reqStillBad)
	if recStillBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 non-bypassable bounds rejection, got %d: %s", recStillBad.Code, recStillBad.Body.String())
	}

	// 5. Recipe download blocks out-of-bounds item cleanly.
	reqRec := httptest.NewRequest(http.MethodPost, "/api/recipes", strings.NewReader(`{"name":"OverTemp","items":[{"tagId":"tag-sp","value":200}]}`))
	reqRec.Header.Set("Content-Type", "application/json")
	reqRec.Header.Set("Authorization", "Bearer tok-admin")
	recRec := httptest.NewRecorder()
	handler.ServeHTTP(recRec, reqRec)
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(recRec.Body.Bytes(), &created)
	if created.ID == "" {
		t.Fatalf("create recipe failed: %d %s", recRec.Code, recRec.Body.String())
	}
	reqDl := httptest.NewRequest(http.MethodPost, "/api/recipes/"+created.ID+"/download", strings.NewReader(`{}`))
	reqDl.Header.Set("Content-Type", "application/json")
	reqDl.Header.Set("Authorization", "Bearer tok-op")
	recDl := httptest.NewRecorder()
	handler.ServeHTTP(recDl, reqDl)
	if !strings.Contains(recDl.Body.String(), "engMax") || !strings.Contains(recDl.Body.String(), `"ok":false`) {
		t.Fatalf("expected recipe download to reject out-of-bounds item, got %d: %s", recDl.Code, recDl.Body.String())
	}

	// 6. Direct ValidateTagWriteBounds (used by MQTT DCMD) catches out-of-bounds & NaN.
	if err := srv.ValidateTagWriteBounds("tag-sp", acquisition.NumberValue(999)); err == nil {
		t.Fatal("expected ValidateTagWriteBounds error for 999")
	}
}
