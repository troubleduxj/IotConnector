package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestBatchTagUpdateAndDeleteAPI(t *testing.T) {
	dir := t.TempDir()
	store := config.NewStore(dir)
	min0 := 0.0
	max100 := 100.0
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels: []domain.Channel{{
			ID: "ch-1", Name: "PLC-1", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: 502, Enabled: false, PollIntervalMs: 1000,
		}},
		Tags: []domain.Tag{
			{ID: "t-1", ChannelID: "ch-1", Name: "PLC-1.V1", Address: "40001", DataType: "UInt16", Unit: "V", Scale: 1, Offset: 0, EngMin: &min0, EngMax: &max100},
			{ID: "t-2", ChannelID: "ch-1", Name: "PLC-1.V2", Address: "40002", DataType: "UInt16", Unit: "V", Scale: 1, Offset: 0},
			{ID: "t-3", ChannelID: "ch-1", Name: "PLC-1.V3", Address: "40003", DataType: "Float", Unit: "A", Scale: 0.1, Offset: 0},
		},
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

	// 1. Operator 无权批量修改 (403)
	req403 := newJSONRequest(http.MethodPut, "/api/tags/batch", `{"tagIds":["t-1"],"patch":{"unit":"kV"}}`)
	req403.Header.Set("Authorization", "Bearer o-tok")
	if rec := serve(h, req403); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator PUT /api/tags/batch, got %d", rec.Code)
	}

	// 2. 非法字段 address 必须 400 拒绝
	reqBadField := newJSONRequest(http.MethodPut, "/api/tags/batch", `{"tagIds":["t-1"],"patch":{"address":"40099"}}`)
	reqBadField.Header.Set("Authorization", "Bearer a-tok")
	if rec := serve(h, reqBadField); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for disallowed batch patch field, got %d", rec.Code)
	}

	// 3. 批量修改 t-1 和 t-2 的 unit 与 scale，并清空 t-1 的 engMin
	reqUpd := newJSONRequest(http.MethodPut, "/api/tags/batch", `{"tagIds":["t-1","t-2","t-missing"],"patch":{"unit":"mV","scale":0.01,"engMin":null}}`)
	reqUpd.Header.Set("Authorization", "Bearer a-tok")
	recUpd := serve(h, reqUpd)
	if recUpd.Code != http.StatusOK {
		t.Fatalf("PUT /api/tags/batch failed %d: %s", recUpd.Code, recUpd.Body.String())
	}
	var updRes struct {
		OK           bool     `json:"ok"`
		UpdatedCount int      `json:"updatedCount"`
		MissingIDs   []string `json:"missingIds"`
	}
	if err := json.Unmarshal(recUpd.Body.Bytes(), &updRes); err != nil || updRes.UpdatedCount != 2 || len(updRes.MissingIDs) != 1 {
		t.Fatalf("unexpected batch update result: %s", recUpd.Body.String())
	}
	for _, tg := range srv.cfg().Tags {
		if tg.ID == "t-1" {
			if tg.Unit != "mV" || tg.Scale != 0.01 || tg.EngMin != nil || tg.EngMax == nil || *tg.EngMax != 100 {
				t.Fatalf("t-1 patch mismatch: %+v", tg)
			}
		}
		if tg.ID == "t-3" && (tg.Unit != "A" || tg.Scale != 0.1) {
			t.Fatalf("unselected t-3 was mutated: %+v", tg)
		}
	}

	// 4. 批量删除 t-1 与 t-2
	reqDel := newJSONRequest(http.MethodPost, "/api/tags/batch-delete", `{"tagIds":["t-1","t-2","t-ghost"]}`)
	reqDel.Header.Set("Authorization", "Bearer a-tok")
	recDel := serve(h, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("POST /api/tags/batch-delete failed %d: %s", recDel.Code, recDel.Body.String())
	}
	var delRes struct {
		DeletedCount int      `json:"deletedCount"`
		MissingIDs   []string `json:"missingIds"`
	}
	if err := json.Unmarshal(recDel.Body.Bytes(), &delRes); err != nil || delRes.DeletedCount != 2 || len(delRes.MissingIDs) != 1 {
		t.Fatalf("unexpected batch delete result: %s", recDel.Body.String())
	}
	if len(srv.cfg().Tags) != 1 || srv.cfg().Tags[0].ID != "t-3" {
		t.Fatalf("expected only t-3 remaining, got %+v", srv.cfg().Tags)
	}
}

func TestShiftTagAddressAndPlaceholders(t *testing.T) {
	cases := []struct {
		proto  string
		addr   string
		vars   map[string]string
		offset int
		want   string
	}{
		{"Modbus TCP", "40001", nil, 100, "40101"},
		{"Modbus TCP", "00001", nil, 16, "00017"},
		{"Mitsubishi MELSEC", "D100", nil, 50, "D150"},
		{"Mitsubishi MELSEC", "X1A", nil, 16, "X2A"},
		{"Omron FINS", "CIO0.05", nil, 10, "CIO10.05"},
		{"IEC 60870-5-104", "IOA:1001", nil, 25, "IOA:1026"},
		{"BACnet/IP", "AI:1", nil, 10, "AI:11"},
		{"Siemens Profinet", "DB{{db}}.Real12", map[string]string{"db": "302"}, 0, "DB302.Real12"},
		{"OPC UA", "ns=2;s={{prefix}}.SpindleTemp", map[string]string{"prefix": "CNC_02"}, 0, "ns=2;s=CNC_02.SpindleTemp"},
	}
	for _, tc := range cases {
		got, err := instantiateTemplateAddress(tc.proto, tc.addr, tc.vars, tc.offset)
		if err != nil {
			t.Errorf("%s %s +%d: unexpected err %v", tc.proto, tc.addr, tc.offset, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s %s +%d: got %q, want %q", tc.proto, tc.addr, tc.offset, got, tc.want)
		}
	}
	if _, err := instantiateTemplateAddress("Modbus TCP", "40001", nil, 20000); err == nil {
		t.Fatalf("expected Modbus out-of-range error")
	}
	if _, err := instantiateTemplateAddress("OPC UA", "ns=2;s={{unknownVar}}.Temp", nil, 0); err == nil {
		t.Fatalf("expected unresolved placeholder error")
	}
}

func TestDeviceTemplatesCRUDFromChannelAndApply(t *testing.T) {
	dir := t.TempDir()
	store := config.NewStore(dir)
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		Channels: []domain.Channel{{
			ID: "ch-opc", Name: "CNC-01", Protocol: acquisition.ProtocolOPCUA, Host: "10.0.0.10", Port: 4840, Enabled: false, PollIntervalMs: 1000,
			Params: map[string]any{"endpointUrl": "opc.tcp://10.0.0.10:4840", "username": "u", "password": "secret-pw", "acquisitionMode": "subscription"},
		}},
		Tags: []domain.Tag{
			{ID: "t-a", ChannelID: "ch-opc", Name: "CNC-01.Temp", Address: "ns=2;s=CNC.Temp", DataType: "Float", Unit: "°C", Scale: 1},
			{ID: "t-b", ChannelID: "ch-opc", Name: "CNC-01.RPM", Address: "ns=2;s=CNC.RPM", DataType: "Int32", Unit: "rpm", Scale: 1},
		},
	}
	engine := acquisition.NewEngine(nil, nil, nil)
	defer func() { _ = engine.Stop(context.Background()) }()

	srv := NewServerWithOptions(cfg, engine, SecurityOptions{
		ConfigStore: &store,
		ViewerToken: "v-tok",
		AdminToken:  "a-tok",
	})
	h := srv.Handler()

	// 1. 列出内置模板（至少 8 套）
	reqList := newJSONRequest(http.MethodGet, "/api/templates", "")
	reqList.Header.Set("Authorization", "Bearer v-tok")
	recList := serve(h, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/templates failed %d: %s", recList.Code, recList.Body.String())
	}
	var listRes struct {
		OK        bool             `json:"ok"`
		Templates []DeviceTemplate `json:"templates"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listRes); err != nil || len(listRes.Templates) < 8 {
		t.Fatalf("expected >=8 built-in templates, got %d", len(listRes.Templates))
	}

	// 2. 内置模板只读保护（PUT / DELETE 必须 403）
	reqDelBuiltIn := newJSONRequest(http.MethodDelete, "/api/templates/tpl_builtin_modbus_meter", "")
	reqDelBuiltIn.Header.Set("Authorization", "Bearer a-tok")
	if rec := serve(h, reqDelBuiltIn); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting built-in template, got %d", rec.Code)
	}

	// 3. 从通道逆向沉淀为自定义模板（自动去敏密码 & 剥离 endpointUrl & 剥离 CNC-01. 前缀）
	reqFrom := newJSONRequest(http.MethodPost, "/api/channels/ch-opc/save-template", `{"name":"我的 CNC 标准模板","vendor":"Fanuc","category":"CNC 机床"}`)
	reqFrom.Header.Set("Authorization", "Bearer a-tok")
	recFrom := serve(h, reqFrom)
	if recFrom.Code != http.StatusCreated {
		t.Fatalf("from-channel failed %d: %s", recFrom.Code, recFrom.Body.String())
	}
	if strings.Contains(recFrom.Body.String(), "secret-pw") || strings.Contains(recFrom.Body.String(), "10.0.0.10") {
		t.Fatalf("extracted template leaked password or endpointUrl: %s", recFrom.Body.String())
	}
	var fromRes struct {
		Template DeviceTemplate `json:"template"`
	}
	_ = json.Unmarshal(recFrom.Body.Bytes(), &fromRes)
	if fromRes.Template.ID == "" || len(fromRes.Template.Tags) != 2 || fromRes.Template.Tags[0].Key != "Temp" {
		t.Fatalf("unexpected extracted template: %+v", fromRes.Template)
	}

	// 4. 套用内置 S7 模板创建新通道（变量 db=302）
	reqApplyCreate := newJSONRequest(http.MethodPost, "/api/templates/tpl_builtin_s7_station/apply",
		`{"mode":"create_channel","channelName":"Line2-S7","host":"192.168.10.20","port":102,"enabled":false,"vars":{"db":"302"}}`)
	reqApplyCreate.Header.Set("Authorization", "Bearer a-tok")
	recApplyCreate := serve(h, reqApplyCreate)
	if recApplyCreate.Code != http.StatusCreated {
		t.Fatalf("apply create_channel failed %d: %s", recApplyCreate.Code, recApplyCreate.Body.String())
	}
	var apply1 struct {
		Channel      domain.Channel `json:"channel"`
		CreatedCount int            `json:"createdCount"`
		Tags         []domain.Tag   `json:"tags"`
	}
	_ = json.Unmarshal(recApplyCreate.Body.Bytes(), &apply1)
	if apply1.CreatedCount != 8 || apply1.Tags[0].Address != "DB302.Real0" || apply1.Tags[0].Name != "Line2-S7.CycleTime" {
		t.Fatalf("unexpected S7 instantiated tags: %+v", apply1)
	}

	// 5. 套用内置 Modbus 模板建通道，随后向同一通道带 addressOffset=100 追加第二台电表点位
	reqM1 := newJSONRequest(http.MethodPost, "/api/templates/tpl_builtin_modbus_meter/apply",
		`{"mode":"create_channel","channelName":"PowerBus","host":"192.168.10.30","port":502,"enabled":false,"tagPrefix":"Meter01"}`)
	reqM1.Header.Set("Authorization", "Bearer a-tok")
	recM1 := serve(h, reqM1)
	if recM1.Code != http.StatusCreated {
		t.Fatalf("modbus create failed %d: %s", recM1.Code, recM1.Body.String())
	}
	var m1 struct {
		Channel domain.Channel `json:"channel"`
	}
	_ = json.Unmarshal(recM1.Body.Bytes(), &m1)

	appendPayload := `{"mode":"append_tags","channelId":"` + m1.Channel.ID + `","tagPrefix":"Meter02","addressOffset":100}`
	reqM2 := newJSONRequest(http.MethodPost, "/api/templates/tpl_builtin_modbus_meter/apply", appendPayload)
	reqM2.Header.Set("Authorization", "Bearer a-tok")
	recM2 := serve(h, reqM2)
	if recM2.Code != http.StatusCreated {
		t.Fatalf("modbus append failed %d: %s", recM2.Code, recM2.Body.String())
	}
	var m2 struct {
		CreatedCount int          `json:"createdCount"`
		Tags         []domain.Tag `json:"tags"`
	}
	_ = json.Unmarshal(recM2.Body.Bytes(), &m2)
	if m2.CreatedCount != 10 || m2.Tags[0].Address != "40101" || m2.Tags[0].Name != "Meter02.VoltageA" {
		t.Fatalf("unexpected Modbus offset append result: %+v", m2)
	}

	// 6. 更新并删除自定义模板
	updCustomBody, _ := json.Marshal(map[string]any{
		"name":     "我的 CNC 模板 v2",
		"protocol": acquisition.ProtocolOPCUA,
		"tags":     fromRes.Template.Tags,
	})
	reqUpdCustom := newJSONRequest(http.MethodPut, "/api/templates/"+fromRes.Template.ID, string(updCustomBody))
	reqUpdCustom.Header.Set("Authorization", "Bearer a-tok")
	if rec := serve(h, reqUpdCustom); rec.Code != http.StatusOK {
		t.Fatalf("PUT custom template failed %d: %s", rec.Code, rec.Body.String())
	}

	reqDelCustom := newJSONRequest(http.MethodDelete, "/api/templates/"+fromRes.Template.ID, "")
	reqDelCustom.Header.Set("Authorization", "Bearer a-tok")
	if rec := serve(h, reqDelCustom); rec.Code != http.StatusOK {
		t.Fatalf("DELETE custom template failed %d: %s", rec.Code, rec.Body.String())
	}
}
