package acquisition

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
)

type quietOPCUALogger struct{}

func (quietOPCUALogger) Debug(string, ...any) {}
func (quietOPCUALogger) Info(string, ...any)  {}
func (quietOPCUALogger) Warn(string, ...any)  {}
func (quietOPCUALogger) Error(string, ...any) {}

func TestConvertOPCUAValue(t *testing.T) {
	value, err := convertOPCUAValue(float32(12.5), "Float")
	if err != nil || value.Number == nil || *value.Number != 12.5 {
		t.Fatalf("unexpected numeric value: %#v %v", value, err)
	}
	value, err = convertOPCUAValue(true, "Bool")
	if err != nil || value.Bool == nil || !*value.Bool {
		t.Fatalf("unexpected bool value: %#v %v", value, err)
	}
	ts := time.Date(2026, 5, 1, 8, 30, 0, 0, time.UTC)
	value, err = convertOPCUAValue(ts, "String")
	if err != nil || value.String == nil || *value.String != "2026-05-01T08:30:00Z" {
		t.Fatalf("unexpected time->string value: %#v %v", value, err)
	}
	value, err = convertOPCUAValue(&ua.LocalizedText{Text: "Running"}, "String")
	if err != nil || value.String == nil || *value.String != "Running" {
		t.Fatalf("unexpected localized text value: %#v %v", value, err)
	}
}

func TestOPCUAStatusQualityAndTimestamp(t *testing.T) {
	if got := opcuaStatusQuality(ua.StatusOK); got != QualityGood {
		t.Fatalf("expected Good, got %s", got)
	}
	if got := opcuaStatusQuality(ua.StatusUncertainLastUsableValue); got != QualityUncertain {
		t.Fatalf("expected Uncertain, got %s", got)
	}
	if got := opcuaStatusQuality(ua.StatusBadNodeIDUnknown); got != QualityBad {
		t.Fatalf("expected Bad, got %s", got)
	}

	srcTime := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	v, _ := ua.NewVariant(float32(42.5))
	dv := &ua.DataValue{
		EncodingMask:    ua.DataValueValue | ua.DataValueStatusCode | ua.DataValueSourceTimestamp,
		Value:           v,
		Status:          ua.StatusUncertainLastUsableValue,
		SourceTimestamp: srcTime,
	}
	nowMs := time.Now().UnixMilli()
	sGw := opcuaDataValueToSample(Tag{ID: "t1", DataType: "Float"}, dv, "gateway", nowMs)
	if sGw.Quality != QualityUncertain || sGw.SampledAt != nowMs || sGw.Value.Number == nil || *sGw.Value.Number != 42.5 {
		t.Fatalf("unexpected gateway-ts uncertain sample: %#v", sGw)
	}
	sSrc := opcuaDataValueToSample(Tag{ID: "t1", DataType: "Float"}, dv, "source", nowMs)
	if sSrc.SampledAt != srcTime.UnixMilli() {
		t.Fatalf("expected source ts %d, got %d", srcTime.UnixMilli(), sSrc.SampledAt)
	}
}

func TestOPCUAClientCertAutoGenerateAndReload(t *testing.T) {
	prev := CurrentOPCUACertDir()
	dir := t.TempDir()
	SetOPCUACertDir(dir)
	defer SetOPCUACertDir(prev)

	first, err := EnsureOPCUAClientCert()
	if err != nil {
		t.Fatalf("EnsureOPCUAClientCert failed: %v", err)
	}
	if len(first.CertDER) == 0 || first.PrivateKey == nil || first.ApplicationURI != DefaultOPCUAApplicationURI {
		t.Fatalf("invalid generated cert info: %+v", first)
	}
	second, err := EnsureOPCUAClientCert()
	if err != nil {
		t.Fatalf("second EnsureOPCUAClientCert failed: %v", err)
	}
	if first.Thumbprint != second.Thumbprint {
		t.Fatalf("expected reused cert thumbprint %s, got %s", first.Thumbprint, second.Thumbprint)
	}
	loadedDER, err := LoadOPCUACertPair(first.DERPath, first.KeyPath)
	if err != nil || loadedDER.Thumbprint != first.Thumbprint {
		t.Fatalf("LoadOPCUACertPair(DER) failed: %v", err)
	}
}

type testOPCUAServer struct {
	srv      *server.Server
	ns       *server.NodeNameSpace
	endpoint string
	port     int
	tempNode *server.Node
	runNode  *server.Node
	modeNode *server.Node
}

func freeLocalTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startEmbeddedOPCUAServer(t *testing.T, withSecurity bool) (*testOPCUAServer, func()) {
	t.Helper()
	port := freeLocalTCPPort(t)
	opts := []server.Option{
		server.EndPoint("127.0.0.1", port),
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous),
		server.ServerName("FactoryBridge Embedded Test OPC UA"),
		server.SetLogger(quietOPCUALogger{}),
	}
	if withSecurity {
		certDir := t.TempDir()
		prev := CurrentOPCUACertDir()
		SetOPCUACertDir(certDir)
		srvCert, err := EnsureOPCUAClientCert()
		SetOPCUACertDir(prev)
		if err != nil {
			t.Fatalf("generate server test cert: %v", err)
		}
		opts = append(opts,
			server.Certificate(srvCert.CertDER),
			server.PrivateKey(srvCert.PrivateKey),
			server.EnableSecurity("Basic256Sha256", ua.MessageSecurityModeSignAndEncrypt),
		)
	}

	srv := server.New(opts...)
	rootNS, _ := srv.Namespace(0)
	rootObj := rootNS.Objects()

	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatalf("start embedded OPC UA server: %v", err)
	}

	ns := server.NewNodeNameSpace(srv, "Line1")
	line1 := ns.Objects()
	rootObj.AddRef(line1, id.HasComponent, true)

	tempNode := ns.AddNewVariableStringNode("Temperature", float32(24.5))
	line1.AddRef(tempNode, id.HasComponent, true)

	runNode := ns.AddNewVariableStringNode("Running", true)
	line1.AddRef(runNode, id.HasComponent, true)

	modeNode := ns.AddNewVariableStringNode("RecipeMode", "AUTO")
	line1.AddRef(modeNode, id.HasComponent, true)
	ep := "opc.tcp://127.0.0.1:" + itoaPort(port)
	// 等待监听就绪
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", "127.0.0.1:"+itoaPort(port), 100*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	cleanup := func() {
		cancel()
		_ = srv.Close()
	}
	return &testOPCUAServer{
		srv:      srv,
		ns:       ns,
		endpoint: ep,
		port:     port,
		tempNode: tempNode,
		runNode:  runNode,
		modeNode: modeNode,
	}, cleanup
}

func itoaPort(p int) string {
	return ua.NewNumericNodeID(0, uint32(p)).String()[2:]
}

func TestOPCUAEmbeddedEndpointsBrowseAndReadWrite(t *testing.T) {
	ts, stop := startEmbeddedOPCUAServer(t, false)
	defer stop()

	chID := "opc-test-browse"
	ClearFrames(chID)
	defer ClearFrames(chID)

	ch := Channel{
		ID:       chID,
		Protocol: ProtocolOPCUA,
		Host:     "127.0.0.1",
		Port:     ts.port,
		Params: map[string]any{
			"endpointUrl":     ts.endpoint,
			"acquisitionMode": "poll",
			"securityMode":    "None",
			"securityPolicy":  "None",
			"authType":        "Anonymous",
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. 端点发现
	eps, err := DiscoverOPCUAEndpoints(ctx, ch)
	if err != nil {
		t.Fatalf("DiscoverOPCUAEndpoints: %v", err)
	}
	if len(eps) == 0 {
		t.Fatalf("expected at least 1 endpoint")
	}

	// 2. 懒加载浏览 ObjectsFolder (i=85)
	rootRes, err := BrowseOPCUANodes(ctx, ch, OPCUABrowseRequest{NodeID: "i=85", IncludeValues: true})
	if err != nil {
		t.Fatalf("BrowseOPCUANodes(i=85): %v", err)
	}
	var line1NodeID string
	for _, n := range rootRes.Nodes {
		if n.DisplayName == "Line1" && n.HasChildren {
			line1NodeID = n.NodeID
			break
		}
	}
	if line1NodeID == "" {
		t.Fatalf("Line1 folder not found under i=85; got %+v", rootRes.Nodes)
	}

	// 3. 展开 Line1 文件夹，验证变量类型与实时值
	lineRes, err := BrowseOPCUANodes(ctx, ch, OPCUABrowseRequest{NodeID: line1NodeID, IncludeValues: true})
	if err != nil {
		t.Fatalf("BrowseOPCUANodes(Line1): %v", err)
	}
	found := map[string]OPCUABrowsedNode{}
	for _, n := range lineRes.Nodes {
		found[n.DisplayName] = n
	}
	tempInfo, ok := found["Temperature"]
	if !ok || tempInfo.SuggestedDataType != "Float" {
		t.Fatalf("unexpected Temperature browsed node: %+v", tempInfo)
	}
	if v, ok := tempInfo.SampleValue.(float32); !ok || v != 24.5 {
		t.Fatalf("expected Temperature sample 24.5, got %#v", tempInfo.SampleValue)
	}
	if runInfo := found["Running"]; runInfo.SuggestedDataType != "Bool" {
		t.Fatalf("expected Running Bool, got %+v", runInfo)
	}
	if modeInfo := found["RecipeMode"]; modeInfo.SuggestedDataType != "String" {
		t.Fatalf("expected RecipeMode String, got %+v", modeInfo)
	}

	// 4. 批量 Read 与 Write 回写
	tags := []Tag{
		{ID: "t-temp", ChannelID: chID, Name: "Temp", Address: ts.tempNode.ID().String(), DataType: "Float"},
		{ID: "t-run", ChannelID: chID, Name: "Run", Address: ts.runNode.ID().String(), DataType: "Bool"},
		{ID: "t-mode", ChannelID: chID, Name: "Mode", Address: ts.modeNode.ID().String(), DataType: "String"},
	}
	drv := newOPCUADriver(ch, tags, func(Sample) {}, func(ChannelStatus) {}).(*opcuaDriver)
	defer func() { _ = drv.Stop(context.Background()) }()

	samples, err := drv.Read(ctx, tags)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(samples) != 3 || samples[0].Quality != QualityGood || *samples[0].Value.Number != 24.5 {
		t.Fatalf("unexpected Read samples: %#v", samples)
	}

	if err := drv.Write(ctx, tags[0], NumberValue(36.75)); err != nil {
		t.Fatalf("Write Temperature: %v", err)
	}
	after, err := drv.Read(ctx, tags[:1])
	if err != nil || len(after) != 1 || after[0].Value.Number == nil || *after[0].Value.Number != 36.75 {
		t.Fatalf("expected Temperature 36.75 after write, got %#v (%v)", after, err)
	}

	// 5. 诊断帧应记录 DISCOVERY / BROWSE / READ / WRITE
	frames := Frames(chID, 50, "")
	if len(frames) == 0 {
		t.Fatalf("expected OPC UA diagnostic frames to be recorded")
	}
	var notes []string
	for _, f := range frames {
		notes = append(notes, f.Note)
	}
	joined := strings.Join(notes, ",")
	for _, want := range []string{"OPCUA DISCOVERY", "OPCUA BROWSE", "OPCUA READ", "OPCUA WRITE"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing diagnostic frame note %q in %s", want, joined)
		}
	}
}

func TestOPCUAEmbeddedSubscriptionLiveUpdates(t *testing.T) {
	ts, stop := startEmbeddedOPCUAServer(t, false)
	defer stop()

	chID := "opc-test-sub"
	ClearFrames(chID)
	defer ClearFrames(chID)

	ch := Channel{
		ID:       chID,
		Protocol: ProtocolOPCUA,
		Host:     "127.0.0.1",
		Port:     ts.port,
		Params: map[string]any{
			"endpointUrl":      ts.endpoint,
			"acquisitionMode":  "subscription",
			"securityMode":     "None",
			"securityPolicy":   "None",
			"authType":         "Anonymous",
			"publishInterval":  100,
			"samplingInterval": 50,
			"queueSize":        4,
		},
	}
	tags := []Tag{
		{ID: "t-temp", ChannelID: chID, Name: "Temp", Address: ts.tempNode.ID().String(), DataType: "Float"},
	}

	var mu sync.Mutex
	received := make([]float64, 0, 8)
	statuses := make([]string, 0, 4)
	updatedCh := make(chan float64, 16)

	drv := newOPCUADriver(ch, tags, func(s Sample) {
		if s.TagID == "t-temp" && s.Quality == QualityGood && s.Value.Number != nil {
			mu.Lock()
			received = append(received, *s.Value.Number)
			mu.Unlock()
			select {
			case updatedCh <- *s.Value.Number:
			default:
			}
		}
	}, func(st ChannelStatus) {
		mu.Lock()
		statuses = append(statuses, st.State)
		mu.Unlock()
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := drv.Start(ctx); err != nil {
		t.Fatalf("Start subscription driver: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := drv.Stop(stopCtx); err != nil {
			t.Errorf("Stop subscription driver: %v", err)
		}
	}()

	// 等待收到首值 24.5
	waitForVal := func(want float64, timeout time.Duration) bool {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case v := <-updatedCh:
				if v == want {
					return true
				}
			case <-timer.C:
				return false
			}
		}
	}
	if !waitForVal(24.5, 4*time.Second) {
		mu.Lock()
		t.Fatalf("did not receive initial subscription value 24.5; got %v statuses=%v", received, statuses)
		mu.Unlock()
	}

	// 服务端变更变量并触发变更通知，验证 Subscription 推送新值 55.25
	ts.ns.SetAttribute(ts.tempNode.ID(), ua.AttributeIDValue, server.DataValueFromValue(float32(55.25)))
	ts.srv.ChangeNotification(ts.tempNode.ID())

	if !waitForVal(55.25, 4*time.Second) {
		mu.Lock()
		t.Fatalf("did not receive subscribed live update 55.25; got %v statuses=%v", received, statuses)
		mu.Unlock()
	}
}

func TestOPCUAEmbeddedSignAndEncryptWithAutoCert(t *testing.T) {
	prevDir := CurrentOPCUACertDir()
	SetOPCUACertDir(t.TempDir())
	defer SetOPCUACertDir(prevDir)

	ts, stop := startEmbeddedOPCUAServer(t, true)
	defer stop()

	ch := Channel{
		ID:       "opc-test-sec",
		Protocol: ProtocolOPCUA,
		Host:     "127.0.0.1",
		Port:     ts.port,
		Params: map[string]any{
			"endpointUrl":     ts.endpoint,
			"acquisitionMode": "poll",
			"securityMode":    "SignAndEncrypt",
			"securityPolicy":  "Basic256Sha256",
			"authType":        "Anonymous",
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 验证不手工填 certFile/keyFile 时自动签发客户端 X.509 证书并成功建立加密通道浏览节点
	res, err := BrowseOPCUANodes(ctx, ch, OPCUABrowseRequest{NodeID: "i=85", IncludeValues: false})
	if err != nil {
		t.Fatalf("SignAndEncrypt browse with auto-cert failed: %v", err)
	}
	if res.TotalReturned == 0 {
		t.Fatalf("expected nodes over encrypted channel, got 0")
	}
}

func TestOPCUAProtoForgeReadWrite(t *testing.T) {
	if os.Getenv("PROTOFORGE_OPCUA") != "1" {
		t.Skip("set PROTOFORGE_OPCUA=1 to run the live ProtoForge OPC UA check")
	}
	driver := newOPCUADriver(
		Channel{ID: "opc-01", Protocol: "OPC UA", Host: "127.0.0.1", Port: 4840, Params: map[string]any{
			"endpointUrl": "opc.tcp://127.0.0.1:4840", "securityMode": "None", "securityPolicy": "None", "authType": "Anonymous",
		}},
		[]Tag{{ID: "tag-8", Address: "ns=2;i=2", DataType: "Float"}},
		func(Sample) {}, func(ChannelStatus) {},
	).(*opcuaDriver)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	read, err := driver.Read(ctx, driver.tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[0].Value.Number == nil {
		t.Fatalf("unexpected OPC UA read: %#v", read)
	}
	if err := driver.Write(ctx, driver.tags[0], NumberValue(*read[0].Value.Number)); err != nil {
		t.Fatal(err)
	}
	_ = driver.Stop(context.Background())
}
