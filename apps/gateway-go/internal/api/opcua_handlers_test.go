package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
)

type apiQuietOPCUALogger struct{}

func (apiQuietOPCUALogger) Debug(string, ...any) {}
func (apiQuietOPCUALogger) Info(string, ...any)  {}
func (apiQuietOPCUALogger) Warn(string, ...any)  {}
func (apiQuietOPCUALogger) Error(string, ...any) {}

func startAPIEmbeddedOPCUA(t *testing.T) (string, int, string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	srv := server.New(
		server.EndPoint("127.0.0.1", port),
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous),
		server.ServerName("API Test OPC UA"),
		server.SetLogger(apiQuietOPCUALogger{}),
	)
	rootNS, _ := srv.Namespace(0)
	rootObj := rootNS.Objects()

	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatalf("start API embedded OPC UA: %v", err)
	}
	ns := server.NewNodeNameSpace(srv, "PlantA")
	folder := ns.Objects()
	rootObj.AddRef(folder, id.HasComponent, true)

	v1 := ns.AddNewVariableStringNode("Pressure", float64(6.4))
	folder.AddRef(v1, id.HasComponent, true)

	v2 := ns.AddNewVariableStringNode("ValveOpen", true)
	folder.AddRef(v2, id.HasComponent, true)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond)
		if derr == nil {
			_ = c.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	ep := fmt.Sprintf("opc.tcp://127.0.0.1:%d", port)
	return ep, port, folder.ID().String(), func() {
		cancel()
		_ = srv.Close()
	}
}

func TestOPCUAEndpointsBrowseCertAndBatchTagsAPI(t *testing.T) {
	ep, port, folderID, stopOPCUA := startAPIEmbeddedOPCUA(t)
	defer stopOPCUA()

	dir := t.TempDir()
	store := config.NewStore(dir)
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels: []domain.Channel{{
			ID:             "ch-opc-1",
			Name:           "OPC-Line1",
			Protocol:       acquisition.ProtocolOPCUA,
			Host:           "127.0.0.1",
			Port:           port,
			Enabled:        false,
			PollIntervalMs: 1000,
			Params: map[string]any{
				"endpointUrl":    ep,
				"securityMode":   "None",
				"securityPolicy": "None",
				"authType":       "Anonymous",
			},
		}},
		Tags: []domain.Tag{},
	}
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(context.Background()) }()

	srv := NewServerWithOptions(cfg, engine, SecurityOptions{
		ConfigStore:   &store,
		ViewerToken:   "v-tok",
		OperatorToken: "o-tok",
		AdminToken:    "a-tok",
	})
	h := srv.Handler()

	// 1. RBAC: viewer 访问 opcua/endpoints 必须 403
	reqForbidden := httptest.NewRequest(http.MethodPost, "/api/channels/ch-opc-1/opcua/endpoints", strings.NewReader(`{}`))
	reqForbidden.Header.Set("Authorization", "Bearer v-tok")
	reqForbidden.Header.Set("Content-Type", "application/json")
	recForbidden := httptest.NewRecorder()
	h.ServeHTTP(recForbidden, reqForbidden)
	if recForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer on opcua/endpoints, got %d", recForbidden.Code)
	}

	// 2. Discover endpoints
	reqEp := httptest.NewRequest(http.MethodPost, "/api/channels/ch-opc-1/opcua/endpoints", strings.NewReader(`{}`))
	reqEp.Header.Set("Authorization", "Bearer a-tok")
	reqEp.Header.Set("Content-Type", "application/json")
	recEp := httptest.NewRecorder()
	h.ServeHTTP(recEp, reqEp)
	if recEp.Code != http.StatusOK {
		t.Fatalf("opcua/endpoints failed %d: %s", recEp.Code, recEp.Body.String())
	}
	var epResp struct {
		OK        bool                           `json:"ok"`
		Endpoints []acquisition.OPCUAEndpointInfo `json:"endpoints"`
	}
	if err := json.Unmarshal(recEp.Body.Bytes(), &epResp); err != nil || !epResp.OK || len(epResp.Endpoints) == 0 {
		t.Fatalf("unexpected endpoints response: %s", recEp.Body.String())
	}

	// 3. Browse folder PlantA
	browsePayload, _ := json.Marshal(map[string]any{"nodeId": folderID, "includeValues": true})
	reqBr := httptest.NewRequest(http.MethodPost, "/api/channels/ch-opc-1/opcua/browse", bytes.NewReader(browsePayload))
	reqBr.Header.Set("Authorization", "Bearer a-tok")
	reqBr.Header.Set("Content-Type", "application/json")
	recBr := httptest.NewRecorder()
	h.ServeHTTP(recBr, reqBr)
	if recBr.Code != http.StatusOK {
		t.Fatalf("opcua/browse failed %d: %s", recBr.Code, recBr.Body.String())
	}
	var brResp struct {
		OK    bool                           `json:"ok"`
		Nodes []acquisition.OPCUABrowsedNode `json:"nodes"`
	}
	if err := json.Unmarshal(recBr.Body.Bytes(), &brResp); err != nil || !brResp.OK || len(brResp.Nodes) != 2 {
		t.Fatalf("expected 2 browsed nodes under PlantA, got: %s", recBr.Body.String())
	}

	// 4. Download OPC UA client certificate (.der & info)
	reqCertInfo := httptest.NewRequest(http.MethodGet, "/api/system/opcua-cert?format=info", nil)
	reqCertInfo.Header.Set("Authorization", "Bearer a-tok")
	recCertInfo := httptest.NewRecorder()
	h.ServeHTTP(recCertInfo, reqCertInfo)
	if recCertInfo.Code != http.StatusOK || !strings.Contains(recCertInfo.Body.String(), acquisition.DefaultOPCUAApplicationURI) {
		t.Fatalf("opcua-cert?format=info failed %d: %s", recCertInfo.Code, recCertInfo.Body.String())
	}

	reqCertDER := httptest.NewRequest(http.MethodGet, "/api/system/opcua-cert", nil)
	reqCertDER.Header.Set("Authorization", "Bearer a-tok")
	recCertDER := httptest.NewRecorder()
	h.ServeHTTP(recCertDER, reqCertDER)
	if recCertDER.Code != http.StatusOK || len(recCertDER.Body.Bytes()) < 200 {
		t.Fatalf("opcua-cert DER failed %d len=%d", recCertDER.Code, recCertDER.Body.Len())
	}

	// 5. POST /api/tags/batch 原子批量建位号 + 去重 + RBAC
	batchTags := make([]map[string]any, 0, len(brResp.Nodes))
	for _, n := range brResp.Nodes {
		batchTags = append(batchTags, map[string]any{
			"name":     "OPC-Line1." + n.DisplayName,
			"address":  n.NodeID,
			"dataType": n.SuggestedDataType,
			"unit":     "",
			"scale":    1,
			"offset":   0,
		})
	}
	batchBody, _ := json.Marshal(map[string]any{
		"channelId":      "ch-opc-1",
		"skipDuplicates": true,
		"tags":           batchTags,
	})

	// Operator 无权批量建位号 (403)
	reqOpBatch := httptest.NewRequest(http.MethodPost, "/api/tags/batch", bytes.NewReader(batchBody))
	reqOpBatch.Header.Set("Authorization", "Bearer o-tok")
	reqOpBatch.Header.Set("Content-Type", "application/json")
	recOpBatch := httptest.NewRecorder()
	h.ServeHTTP(recOpBatch, reqOpBatch)
	if recOpBatch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator on tags/batch, got %d", recOpBatch.Code)
	}

	// Admin/Engineer 首次批量导入应新建 2 条
	reqBatch1 := httptest.NewRequest(http.MethodPost, "/api/tags/batch", bytes.NewReader(batchBody))
	reqBatch1.Header.Set("Authorization", "Bearer a-tok")
	reqBatch1.Header.Set("Content-Type", "application/json")
	recBatch1 := httptest.NewRecorder()
	h.ServeHTTP(recBatch1, reqBatch1)
	if recBatch1.Code != http.StatusCreated {
		t.Fatalf("tags/batch first call failed %d: %s", recBatch1.Code, recBatch1.Body.String())
	}
	var b1 struct {
		OK           bool         `json:"ok"`
		CreatedCount int          `json:"createdCount"`
		Skipped      int          `json:"skipped"`
		Created      []domain.Tag `json:"created"`
	}
	if err := json.Unmarshal(recBatch1.Body.Bytes(), &b1); err != nil || b1.CreatedCount != 2 || b1.Skipped != 0 {
		t.Fatalf("unexpected batch1 result: %s", recBatch1.Body.String())
	}

	// 第二次重复导入应全部跳过 (createdCount=0, skipped=2)
	reqBatch2 := httptest.NewRequest(http.MethodPost, "/api/tags/batch", bytes.NewReader(batchBody))
	reqBatch2.Header.Set("Authorization", "Bearer a-tok")
	reqBatch2.Header.Set("Content-Type", "application/json")
	recBatch2 := httptest.NewRecorder()
	h.ServeHTTP(recBatch2, reqBatch2)
	if recBatch2.Code != http.StatusCreated {
		t.Fatalf("tags/batch second call failed %d: %s", recBatch2.Code, recBatch2.Body.String())
	}
	var b2 struct {
		CreatedCount int `json:"createdCount"`
		Skipped      int `json:"skipped"`
	}
	if err := json.Unmarshal(recBatch2.Body.Bytes(), &b2); err != nil || b2.CreatedCount != 0 || b2.Skipped != 2 {
		t.Fatalf("expected 0 created / 2 skipped on duplicate batch, got: %s", recBatch2.Body.String())
	}
}
