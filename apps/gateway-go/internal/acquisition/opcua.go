package acquisition

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

type opcuaConfig struct {
	EndpointURL        string
	AcquisitionMode    string // subscription | poll
	SecurityMode       string // None | Sign | SignAndEncrypt
	SecurityPolicy     string // None | Basic128Rsa15 | Basic256 | Basic256Sha256 | Aes128_Sha256_RsaOaep | Aes256_Sha256_RsaPss
	AuthType           string // Anonymous | Username | Certificate
	Username           string
	Password           string
	CertFile           string
	KeyFile            string
	UserCertFile       string
	UserKeyFile        string
	PublishIntervalMs  int
	SamplingIntervalMs int
	QueueSize          int
	DeadbandType       string // None | Absolute | Percent
	DeadbandValue      float64
	TimestampSource    string // gateway | source
	MaxNodesPerRequest int
}

func parseOPCUAConfig(ch Channel) opcuaConfig {
	p := ch.Params
	defaultEp := ""
	if strings.TrimSpace(ch.Host) != "" && ch.Port > 0 {
		defaultEp = fmt.Sprintf("opc.tcp://%s:%d", strings.TrimSpace(ch.Host), ch.Port)
	}
	mode := strings.ToLower(strings.TrimSpace(paramStr(p, "acquisitionMode", "subscription")))
	if mode != "poll" {
		mode = "subscription"
	}
	secMode := strings.TrimSpace(paramStr(p, "securityMode", "None"))
	if secMode == "" {
		secMode = "None"
	}
	secPolicy := strings.TrimSpace(paramStr(p, "securityPolicy", "None"))
	if strings.EqualFold(secMode, "None") {
		secPolicy = "None"
	} else if secPolicy == "" {
		secPolicy = "Basic256Sha256"
	}
	authType := strings.TrimSpace(paramStr(p, "authType", "Anonymous"))
	if authType == "" {
		authType = "Anonymous"
	}
	pubMs := paramInt(p, "publishInterval", 250)
	if pubMs < 50 {
		pubMs = 50
	}
	if pubMs > 60000 {
		pubMs = 60000
	}
	sampMs := paramInt(p, "samplingInterval", -1)
	if sampMs < -1 {
		sampMs = -1
	}
	if sampMs > 60000 {
		sampMs = 60000
	}
	queueSize := paramInt(p, "queueSize", 1)
	if queueSize < 1 {
		queueSize = 1
	}
	if queueSize > 100 {
		queueSize = 100
	}
	dbType := strings.TrimSpace(paramStr(p, "deadbandType", "None"))
	switch strings.ToLower(dbType) {
	case "absolute":
		dbType = "Absolute"
	case "percent":
		dbType = "Percent"
	default:
		dbType = "None"
	}
	dbVal := opcuaFloatParam(p, "deadbandValue", 0)
	if dbVal < 0 || math.IsNaN(dbVal) || math.IsInf(dbVal, 0) {
		dbVal = 0
	}
	tsSource := strings.ToLower(strings.TrimSpace(paramStr(p, "timestampSource", "gateway")))
	if tsSource != "source" {
		tsSource = "gateway"
	}
	maxNodes := paramInt(p, "maxNodesPerRequest", 100)
	if maxNodes < 10 {
		maxNodes = 10
	}
	if maxNodes > 500 {
		maxNodes = 500
	}
	return opcuaConfig{
		EndpointURL:        strings.TrimSpace(paramStr(p, "endpointUrl", defaultEp)),
		AcquisitionMode:    mode,
		SecurityMode:       secMode,
		SecurityPolicy:     secPolicy,
		AuthType:           authType,
		Username:           ResolveRDBEnvValue(paramStr(p, "username", "")),
		Password:           ResolveRDBEnvValue(paramStr(p, "password", "")),
		CertFile:           strings.TrimSpace(paramStr(p, "certFile", "")),
		KeyFile:            strings.TrimSpace(paramStr(p, "keyFile", "")),
		UserCertFile:       strings.TrimSpace(paramStr(p, "userCertFile", "")),
		UserKeyFile:        strings.TrimSpace(paramStr(p, "userKeyFile", "")),
		PublishIntervalMs:  pubMs,
		SamplingIntervalMs: sampMs,
		QueueSize:          queueSize,
		DeadbandType:       dbType,
		DeadbandValue:      dbVal,
		TimestampSource:    tsSource,
		MaxNodesPerRequest: maxNodes,
	}
}

func opcuaFloatParam(p map[string]any, key string, fallback float64) float64 {
	if p == nil {
		return fallback
	}
	v, ok := p[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return parsed
		}
	}
	return fallback
}

type opcuaDriver struct {
	channel   Channel
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)
	mu        sync.Mutex
	client    *opcua.Client
	cancel    context.CancelFunc
	done      chan struct{}
}

func newOPCUADriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	return &opcuaDriver{channel: channel, tags: tags, publish: publish, setStatus: setStatus}
}

func (d *opcuaDriver) Start(parent context.Context) error {
	d.mu.Lock()
	if d.cancel != nil {
		d.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()

	cfg := parseOPCUAConfig(d.channel)
	go func() {
		defer close(d.done)
		if cfg.AcquisitionMode == "poll" {
			runPollLoop(ctx, d.channel, 200*time.Millisecond, d.tags, d.Read, d.publish, d.setStatus)
		} else {
			d.runSubscriptionLoop(ctx, cfg)
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		d.resetClient(closeCtx)
		closeCancel()
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "disabled", Detail: "stopped"})
	}()
	return nil
}

func (d *opcuaDriver) Stop(ctx context.Context) error {
	d.mu.Lock()
	cancel, done := d.cancel, d.done
	d.cancel = nil
	d.mu.Unlock()

	if cancel == nil {
		d.resetClient(ctx)
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		d.resetClient(context.Background())
		return ctx.Err()
	}
}

func (d *opcuaDriver) runSubscriptionLoop(ctx context.Context, cfg opcuaConfig) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "connecting", Detail: "connecting OPC UA subscription"})

		err := d.runSingleSubscriptionSession(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = time.Second
			continue
		}
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "offline", Detail: err.Error()})
		if d.channel.ID != "" {
			recordFrameWithNote(d.channel.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA SUB ERR")
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (d *opcuaDriver) runSingleSubscriptionSession(ctx context.Context, cfg opcuaConfig) error {
	started := time.Now()
	client, err := d.ensureClient(ctx)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		d.resetClient(closeCtx)
	}()

	if len(d.tags) == 0 {
		ms := time.Since(started).Milliseconds()
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: "subscription idle (0 tags)", CycleMs: &ms})
		<-ctx.Done()
		return nil
	}

	now := time.Now().UnixMilli()
	type parsedTag struct {
		tag    Tag
		nodeID *ua.NodeID
		handle uint32
	}
	valid := make([]parsedTag, 0, len(d.tags))
	byHandle := make(map[uint32]Tag, len(d.tags))
	for i, tag := range d.tags {
		nid, parseErr := ua.ParseNodeID(strings.TrimSpace(tag.Address))
		if parseErr != nil {
			d.publish(Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now})
			continue
		}
		handle := uint32(i + 1)
		valid = append(valid, parsedTag{tag: tag, nodeID: nid, handle: handle})
		byHandle[handle] = tag
	}
	if len(valid) == 0 {
		ms := time.Since(started).Milliseconds()
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: "subscription active (no valid NodeIds)", CycleMs: &ms})
		<-ctx.Done()
		return nil
	}

	// 首次订阅前先执行一次批量 Read，确保静态/低频位号立刻具备初始快照
	validTags := make([]Tag, len(valid))
	for i, pt := range valid {
		validTags[i] = pt.tag
	}
	initReadStart := time.Now()
	if samples, rerr := d.readWithClient(ctx, client, cfg, validTags); rerr == nil {
		for _, s := range samples {
			d.publish(s)
		}
	} else if ctx.Err() != nil {
		return ctx.Err()
	}
	cycleMs := time.Since(initReadStart).Milliseconds()

	notifyCh := make(chan *opcua.PublishNotificationData, 256)
	sub, err := client.Subscribe(ctx, &opcua.SubscriptionParameters{
		Interval:                   time.Duration(cfg.PublishIntervalMs) * time.Millisecond,
		LifetimeCount:              60,
		MaxKeepAliveCount:          10,
		MaxNotificationsPerPublish: 1000,
	}, notifyCh)
	if err != nil {
		return fmt.Errorf("创建 OPC UA Subscription 失败: %w", err)
	}
	defer func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sub.Cancel(cancelCtx)
	}()

	if d.channel.ID != "" {
		dbInfo := cfg.DeadbandType
		if cfg.DeadbandType != "None" {
			dbInfo = fmt.Sprintf("%s(%g)", cfg.DeadbandType, cfg.DeadbandValue)
		}
		txMsg := fmt.Sprintf("SUB CREATE id=%d interval=%dms sampling=%dms queue=%d deadband=%s items=%d",
			sub.SubscriptionID, cfg.PublishIntervalMs, cfg.SamplingIntervalMs, cfg.QueueSize, dbInfo, len(valid))
		recordFrameWithNote(d.channel.ID, "TX", []byte(txMsg), "OPCUA SUB")
	}

	okItems := 0
	var badNotes []string
	batchSize := cfg.MaxNodesPerRequest
	for start := 0; start < len(valid); start += batchSize {
		end := start + batchSize
		if end > len(valid) {
			end = len(valid)
		}
		chunk := valid[start:end]
		reqs := make([]*ua.MonitoredItemCreateRequest, 0, len(chunk))
		for _, pt := range chunk {
			params := &ua.MonitoringParameters{
				ClientHandle:     pt.handle,
				SamplingInterval: float64(cfg.SamplingIntervalMs),
				QueueSize:        uint32(cfg.QueueSize),
				DiscardOldest:    true,
			}
			// OPC UA Part 4 §7.17.2：死区过滤器仅允许应用于数值型节点，Bool/String 挂载会被服务端拒收（BadFilterNotAllowed）
			if filter := buildOPCUADeadbandFilter(cfg, pt.tag.DataType); filter != nil {
				params.Filter = filter
			}
			reqs = append(reqs, &ua.MonitoredItemCreateRequest{
				ItemToMonitor: &ua.ReadValueID{
					NodeID:       pt.nodeID,
					AttributeID:  ua.AttributeIDValue,
					DataEncoding: &ua.QualifiedName{},
				},
				MonitoringMode:      ua.MonitoringModeReporting,
				RequestedParameters: params,
			})
		}
		resp, merr := sub.Monitor(ctx, ua.TimestampsToReturnBoth, reqs...)
		if merr != nil {
			return fmt.Errorf("注册 OPC UA MonitoredItems 失败: %w", merr)
		}
		for i, pt := range chunk {
			if i < len(resp.Results) && resp.Results[i] != nil && resp.Results[i].StatusCode == ua.StatusOK {
				okItems++
			} else {
				sc := ua.StatusBad
				if i < len(resp.Results) && resp.Results[i] != nil {
					sc = resp.Results[i].StatusCode
				}
				nowBad := time.Now().UnixMilli()
				d.publish(Sample{TagID: pt.tag.ID, Quality: QualityBad, SampledAt: nowBad, ReceivedAt: nowBad})
				if len(badNotes) < 5 {
					badNotes = append(badNotes, fmt.Sprintf("%s=%s", pt.tag.Address, opcuaStatusShortLabel(sc)))
				}
			}
		}
	}

	if d.channel.ID != "" {
		rxMsg := fmt.Sprintf("SUB ACTIVE id=%d revised=%dms ok=%d/%d",
			sub.SubscriptionID, sub.RevisedPublishingInterval.Milliseconds(), okItems, len(valid))
		if len(badNotes) > 0 {
			rxMsg += " rejected=[" + strings.Join(badNotes, ", ") + "]"
		}
		recordFrameWithNote(d.channel.ID, "RX", []byte(rxMsg), "OPCUA SUB")
	}

	detail := fmt.Sprintf("subscription active (%d/%d items, %dms)", okItems, len(valid), sub.RevisedPublishingInterval.Milliseconds())
	d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: detail, CycleMs: &cycleMs})

	for {
		select {
		case <-ctx.Done():
			return nil
		case notif, ok := <-notifyCh:
			if !ok {
				return fmt.Errorf("OPC UA 订阅通知通道已关闭")
			}
			if notif == nil {
				continue
			}
			if notif.Error != nil {
				return fmt.Errorf("OPC UA 订阅异常: %w", notif.Error)
			}
			dcn, ok := notif.Value.(*ua.DataChangeNotification)
			if !ok || dcn == nil || len(dcn.MonitoredItems) == 0 {
				continue
			}
			recvNow := time.Now().UnixMilli()
			var traceParts []string
			for _, mi := range dcn.MonitoredItems {
				if mi == nil {
					continue
				}
				tag, exists := byHandle[mi.ClientHandle]
				if !exists {
					continue
				}
				sample := opcuaDataValueToSample(tag, mi.Value, cfg.TimestampSource, recvNow)
				d.publish(sample)
				if d.channel.ID != "" && len(traceParts) < 5 {
					traceParts = append(traceParts, fmt.Sprintf("%s=%s[%s]", tag.Address, formatSampleValueShort(sample), sample.Quality))
				}
			}
			if d.channel.ID != "" && len(traceParts) > 0 {
				extra := ""
				if len(dcn.MonitoredItems) > len(traceParts) {
					extra = fmt.Sprintf(" ...+%d more", len(dcn.MonitoredItems)-len(traceParts))
				}
				summary := fmt.Sprintf("SUB DATA %d changes: %s%s", len(dcn.MonitoredItems), strings.Join(traceParts, ", "), extra)
				recordFrameWithNote(d.channel.ID, "RX", []byte(summary), "OPCUA SUB")
			}
		}
	}
}

func buildOPCUADeadbandFilter(cfg opcuaConfig, dataType string) *ua.ExtensionObject {
	if cfg.DeadbandType == "None" || cfg.DeadbandValue <= 0 {
		return nil
	}
	switch dataType {
	case "Bool", "String":
		return nil
	}
	var dbType uint32
	switch cfg.DeadbandType {
	case "Absolute":
		dbType = uint32(ua.DeadbandTypeAbsolute)
	case "Percent":
		dbType = uint32(ua.DeadbandTypePercent)
	default:
		return nil
	}
	return ua.NewExtensionObject(&ua.DataChangeFilter{
		Trigger:       ua.DataChangeTriggerStatusValue,
		DeadbandType:  dbType,
		DeadbandValue: cfg.DeadbandValue,
	})
}

func (d *opcuaDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	client, err := d.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	cfg := parseOPCUAConfig(d.channel)
	samples, err := d.readWithClient(ctx, client, cfg, tags)
	if err != nil {
		d.resetClient(ctx)
		return nil, err
	}
	return samples, nil
}

func (d *opcuaDriver) readWithClient(ctx context.Context, client *opcua.Client, cfg opcuaConfig, tags []Tag) ([]Sample, error) {
	started := time.Now()
	now := started.UnixMilli()
	nodesToRead := make([]*ua.ReadValueID, 0, len(tags))
	validTags := make([]Tag, 0, len(tags))
	result := make([]Sample, 0, len(tags))

	for _, tag := range tags {
		id, parseErr := ua.ParseNodeID(strings.TrimSpace(tag.Address))
		if parseErr != nil {
			result = append(result, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now})
			continue
		}
		validTags = append(validTags, tag)
		nodesToRead = append(nodesToRead, &ua.ReadValueID{
			NodeID:      id,
			AttributeID: ua.AttributeIDValue,
		})
	}
	if len(nodesToRead) == 0 {
		return result, nil
	}

	if d.channel.ID != "" {
		recordFrameWithNote(d.channel.ID, "TX", []byte(fmt.Sprintf("READ nodes=%d", len(nodesToRead))), "OPCUA READ")
	}

	good, uncertain, bad := 0, 0, 0
	batchSize := cfg.MaxNodesPerRequest
	for start := 0; start < len(nodesToRead); start += batchSize {
		end := start + batchSize
		if end > len(nodesToRead) {
			end = len(nodesToRead)
		}
		resp, err := client.Read(ctx, &ua.ReadRequest{
			MaxAge:             0,
			NodesToRead:        nodesToRead[start:end],
			TimestampsToReturn: ua.TimestampsToReturnBoth,
		})
		if err != nil {
			if d.channel.ID != "" {
				recordFrameWithNote(d.channel.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA READ ERR")
			}
			return nil, err
		}
		recvNow := time.Now().UnixMilli()
		for i, tag := range validTags[start:end] {
			var dv *ua.DataValue
			if resp != nil && i < len(resp.Results) {
				dv = resp.Results[i]
			}
			sample := opcuaDataValueToSample(tag, dv, cfg.TimestampSource, recvNow)
			switch sample.Quality {
			case QualityGood:
				good++
			case QualityUncertain:
				uncertain++
			default:
				bad++
			}
			result = append(result, sample)
		}
	}

	if d.channel.ID != "" {
		summary := fmt.Sprintf("READ OK total=%d good=%d uncertain=%d bad=%d (%dms)",
			len(validTags), good, uncertain, bad, time.Since(started).Milliseconds())
		recordFrameWithNote(d.channel.ID, "RX", []byte(summary), "OPCUA READ")
	}
	return result, nil
}

func (d *opcuaDriver) Write(ctx context.Context, tag Tag, value Value) error {
	id, err := ua.ParseNodeID(strings.TrimSpace(tag.Address))
	if err != nil {
		return err
	}
	candidates, err := opcuaWriteCandidates(tag.DataType, value)
	if err != nil {
		return err
	}
	client, err := d.ensureClient(ctx)
	if err != nil {
		return err
	}
	if d.channel.ID != "" {
		txMsg := fmt.Sprintf("WRITE %s (%s) = %s", tag.Address, tag.DataType, formatWriteValueShort(value))
		recordFrameWithNote(d.channel.ID, "TX", []byte(txMsg), "OPCUA WRITE")
	}

	var lastErr error
	for _, raw := range candidates {
		variant, verr := ua.NewVariant(raw)
		if verr != nil {
			lastErr = verr
			continue
		}
		response, werr := client.Write(ctx, &ua.WriteRequest{NodesToWrite: []*ua.WriteValue{{
			NodeID:      id,
			AttributeID: ua.AttributeIDValue,
			Value:       &ua.DataValue{EncodingMask: ua.DataValueValue, Value: variant},
		}}})
		if werr != nil {
			d.resetClient(ctx)
			if d.channel.ID != "" {
				recordFrameWithNote(d.channel.ID, "RX", []byte("WRITE ERR: "+werr.Error()), "OPCUA WRITE ERR")
			}
			return werr
		}
		if len(response.Results) > 0 && response.Results[0] == ua.StatusOK {
			if d.channel.ID != "" {
				recordFrameWithNote(d.channel.ID, "RX", []byte(fmt.Sprintf("WRITE OK %s (%T)", tag.Address, raw)), "OPCUA WRITE")
			}
			return nil
		}
		if len(response.Results) > 0 && response.Results[0] == ua.StatusBadTypeMismatch {
			lastErr = fmt.Errorf("OPC UA write %s: %s", tag.Address, response.Results[0])
			continue
		}
		if len(response.Results) == 0 {
			lastErr = fmt.Errorf("OPC UA write returned no status")
			break
		}
		lastErr = fmt.Errorf("OPC UA write %s: %s", tag.Address, response.Results[0])
		break
	}
	if d.channel.ID != "" && lastErr != nil {
		recordFrameWithNote(d.channel.ID, "RX", []byte("WRITE ERR: "+lastErr.Error()), "OPCUA WRITE ERR")
	}
	return lastErr
}

func opcuaWriteCandidates(dataType string, value Value) ([]any, error) {
	switch dataType {
	case "Bool":
		if value.Bool == nil {
			return nil, fmt.Errorf("OPC UA Bool write requires bool value")
		}
		return []any{*value.Bool}, nil
	case "String":
		if value.String == nil {
			return nil, fmt.Errorf("OPC UA String write requires string value")
		}
		return []any{*value.String}, nil
	default:
		if value.Number == nil {
			return nil, fmt.Errorf("OPC UA numeric write requires numeric value")
		}
		num := *value.Number
		switch dataType {
		case "Float":
			// 优先 Float32，服务端类型不匹配时自动回退 Double
			return []any{float32(num), num}, nil
		case "Double":
			return []any{num, float32(num)}, nil
		case "Int16":
			return []any{int16(num), int32(num)}, nil
		case "UInt16":
			return []any{uint16(num), uint32(num)}, nil
		case "Int32":
			return []any{int32(num), uint32(num), int64(num)}, nil
		default:
			return []any{num}, nil
		}
	}
}

func (d *opcuaDriver) Test(ctx context.Context, tags []Tag) error {
	if len(tags) == 0 {
		_, err := d.ensureClient(ctx)
		return err
	}
	_, err := d.Read(ctx, tags[:1])
	return err
}

func (d *opcuaDriver) ensureClient(ctx context.Context) (*opcua.Client, error) {
	d.mu.Lock()
	existing := d.client
	d.mu.Unlock()
	if existing != nil {
		return existing, nil
	}

	client, err := dialOPCUAClient(ctx, d.channel)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	if d.client != nil {
		existing = d.client
		d.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = client.Close(closeCtx)
		cancel()
		return existing, nil
	}
	d.client = client
	d.mu.Unlock()
	return client, nil
}

func (d *opcuaDriver) resetClient(ctx context.Context) {
	d.mu.Lock()
	client := d.client
	d.client = nil
	d.mu.Unlock()
	if client != nil {
		_ = client.Close(ctx)
	}
}

// dialOPCUAClient 使用标准 GetEndpoints → SelectEndpoint → SecurityFromEndpoint 握手建立 OPC UA 会话，
// 保留用户配置的 EndpointURL 拨号（兼容 NAT/Docker），并按需自动签发或加载客户端 X.509 证书。
func dialOPCUAClient(ctx context.Context, ch Channel) (*opcua.Client, error) {
	cfg := parseOPCUAConfig(ch)
	if cfg.EndpointURL == "" {
		return nil, fmt.Errorf("OPC UA endpointUrl 不能为空")
	}

	secMode := ua.MessageSecurityModeFromString(cfg.SecurityMode)
	if secMode == ua.MessageSecurityModeInvalid {
		secMode = ua.MessageSecurityModeNone
	}
	tokenType := opcuaUserTokenType(cfg.AuthType)

	if ch.ID != "" {
		txMsg := fmt.Sprintf("CONNECT %s mode=%s policy=%s auth=%s", cfg.EndpointURL, opcuaSecurityModeLabel(secMode), cfg.SecurityPolicy, cfg.AuthType)
		recordFrameWithNote(ch.ID, "TX", []byte(txMsg), "OPCUA CONNECT")
	}

	started := time.Now()
	endpoints, epErr := opcua.GetEndpoints(ctx, cfg.EndpointURL)
	if epErr != nil {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+epErr.Error()), "OPCUA CONNECT ERR")
		}
		return nil, fmt.Errorf("OPC UA 获取端点失败 (%s): %w", cfg.EndpointURL, epErr)
	}

	var opts []opcua.Option
	ep, selErr := opcua.SelectEndpoint(endpoints, cfg.SecurityPolicy, secMode)
	if selErr == nil && ep != nil {
		if !endpointSupportsToken(ep, tokenType) {
			avail := opcuaEndpointAuthLabels(ep)
			err := fmt.Errorf("目标端点 (%s/%s) 不支持 %s 认证；可用认证方式: %v",
				opcuaSecurityModeLabel(secMode), cfg.SecurityPolicy, cfg.AuthType, avail)
			if ch.ID != "" {
				recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA CONNECT ERR")
			}
			return nil, err
		}
		opts = append(opts, opcua.SecurityFromEndpoint(ep, tokenType))
	} else {
		if secMode != ua.MessageSecurityModeNone || tokenType != ua.UserTokenTypeAnonymous {
			err := fmt.Errorf("未找到匹配的 OPC UA 端点 (mode=%s, policy=%s)；服务端提供 %d 个端点: %s",
				opcuaSecurityModeLabel(secMode), cfg.SecurityPolicy, len(endpoints), summarizeEndpoints(endpoints))
			if ch.ID != "" {
				recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA CONNECT ERR")
			}
			return nil, err
		}
		opts = append(opts,
			opcua.SecurityMode(ua.MessageSecurityModeNone),
			opcua.SecurityPolicy(ua.SecurityPolicyURINone),
		)
	}

	var appCert *OPCUACertInfo
	needChannelCert := secMode != ua.MessageSecurityModeNone
	needUserCert := tokenType == ua.UserTokenTypeCertificate
	if needChannelCert || needUserCert {
		var cerr error
		if cfg.CertFile != "" || cfg.KeyFile != "" {
			if cfg.CertFile == "" || cfg.KeyFile == "" {
				return nil, fmt.Errorf("使用自定义 OPC UA 证书时须同时填写 certFile 和 keyFile，或留空自动生成")
			}
			appCert, cerr = LoadOPCUACertPair(cfg.CertFile, cfg.KeyFile)
		} else {
			appCert, cerr = EnsureOPCUAClientCert()
		}
		if cerr != nil {
			return nil, cerr
		}
		if needChannelCert {
			opts = append(opts, opcua.Certificate(appCert.CertDER), opcua.PrivateKey(appCert.PrivateKey))
		}
	}

	switch tokenType {
	case ua.UserTokenTypeUserName:
		opts = append(opts, opcua.AuthUsername(cfg.Username, cfg.Password))
	case ua.UserTokenTypeCertificate:
		userCertDER := appCert.CertDER
		userPrivKey := appCert.PrivateKey
		if cfg.UserCertFile != "" {
			if cfg.UserKeyFile != "" {
				uc, uerr := LoadOPCUACertPair(cfg.UserCertFile, cfg.UserKeyFile)
				if uerr != nil {
					return nil, uerr
				}
				userCertDER = uc.CertDER
				userPrivKey = uc.PrivateKey
			} else {
				der, uerr := loadOPCUACertOnly(cfg.UserCertFile)
				if uerr != nil {
					return nil, uerr
				}
				userCertDER = der
			}
		}
		opts = append(opts, opcua.AuthCertificate(userCertDER))
		if !needChannelCert && userPrivKey != nil {
			opts = append(opts, opcua.PrivateKey(userPrivKey))
		}
	default:
		opts = append(opts, opcua.AuthAnonymous())
	}

	// 始终沿用用户配置的 EndpointURL 拨号（防止 NAT/Docker 服务端下发内网不可达主机名）
	client, err := opcua.NewClient(cfg.EndpointURL, opts...)
	if err != nil {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA CONNECT ERR")
		}
		return nil, err
	}
	if err := client.Connect(ctx); err != nil {
		if ch.ID != "" {
			recordFrameWithNote(ch.ID, "RX", []byte("ERR: "+err.Error()), "OPCUA CONNECT ERR")
		}
		return nil, err
	}
	if ch.ID != "" {
		rxMsg := fmt.Sprintf("CONNECTED %s (%dms)", cfg.EndpointURL, time.Since(started).Milliseconds())
		recordFrameWithNote(ch.ID, "RX", []byte(rxMsg), "OPCUA CONNECT")
	}
	return client, nil
}

func opcuaUserTokenType(authType string) ua.UserTokenType {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "username":
		return ua.UserTokenTypeUserName
	case "certificate":
		return ua.UserTokenTypeCertificate
	default:
		return ua.UserTokenTypeAnonymous
	}
}

func endpointSupportsToken(ep *ua.EndpointDescription, want ua.UserTokenType) bool {
	if ep == nil || len(ep.UserIdentityTokens) == 0 {
		return want == ua.UserTokenTypeAnonymous
	}
	for _, tok := range ep.UserIdentityTokens {
		if tok != nil && tok.TokenType == want {
			return true
		}
	}
	return false
}

func summarizeEndpoints(eps []*ua.EndpointDescription) string {
	if len(eps) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, min(len(eps), 6))
	for i, ep := range eps {
		if i >= 6 {
			parts = append(parts, fmt.Sprintf("...+%d", len(eps)-6))
			break
		}
		if ep == nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s/%s", opcuaSecurityModeLabel(ep.SecurityMode), opcuaPolicyShortName(ep.SecurityPolicyURI)))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func opcuaStatusQuality(sc ua.StatusCode) Quality {
	switch sc & 0xC0000000 {
	case 0x00000000:
		return QualityGood
	case 0x40000000:
		return QualityUncertain
	default:
		return QualityBad
	}
}

func opcuaStatusShortLabel(sc ua.StatusCode) string {
	if sc == ua.StatusOK {
		return "Good"
	}
	s := sc.Error()
	if idx := strings.Index(s, " "); idx > 0 {
		return s[:idx]
	}
	return s
}

func opcuaSampleTimestamp(dv *ua.DataValue, sourceMode string, nowMs int64) int64 {
	if sourceMode == "source" && dv != nil {
		if !dv.SourceTimestamp.IsZero() && dv.SourceTimestamp.Year() >= 2000 {
			return dv.SourceTimestamp.UnixMilli()
		}
		if !dv.ServerTimestamp.IsZero() && dv.ServerTimestamp.Year() >= 2000 {
			return dv.ServerTimestamp.UnixMilli()
		}
	}
	return nowMs
}

func opcuaDataValueToSample(tag Tag, dv *ua.DataValue, timestampSource string, recvNow int64) Sample {
	if dv == nil {
		return Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: recvNow, ReceivedAt: recvNow}
	}
	ts := opcuaSampleTimestamp(dv, timestampSource, recvNow)
	qual := opcuaStatusQuality(dv.Status)
	if qual == QualityBad || dv.Value == nil {
		return Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: ts, ReceivedAt: recvNow}
	}
	converted, convErr := convertOPCUAValue(dv.Value.Value(), tag.DataType)
	if convErr != nil {
		return Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: ts, ReceivedAt: recvNow}
	}
	return Sample{TagID: tag.ID, Value: converted, Quality: qual, SampledAt: ts, ReceivedAt: recvNow}
}

func formatSampleValueShort(s Sample) string {
	switch {
	case s.Value.Number != nil:
		return strconv.FormatFloat(*s.Value.Number, 'g', 7, 64)
	case s.Value.Bool != nil:
		return strconv.FormatBool(*s.Value.Bool)
	case s.Value.String != nil:
		v := *s.Value.String
		if len(v) > 32 {
			v = v[:32] + "..."
		}
		return strconv.Quote(v)
	default:
		return "null"
	}
}

func formatWriteValueShort(v Value) string {
	switch {
	case v.Number != nil:
		return strconv.FormatFloat(*v.Number, 'f', -1, 64)
	case v.Bool != nil:
		return strconv.FormatBool(*v.Bool)
	case v.String != nil:
		return strconv.Quote(*v.String)
	default:
		return "null"
	}
}

func convertOPCUAValue(value any, dataType string) (Value, error) {
	switch dataType {
	case "Bool":
		if v, ok := value.(bool); ok {
			return BoolValue(v), nil
		}
	case "String":
		switch v := value.(type) {
		case string:
			return StringValue(v), nil
		case time.Time:
			if v.IsZero() {
				return StringValue(""), nil
			}
			return StringValue(v.UTC().Format(time.RFC3339)), nil
		case *ua.LocalizedText:
			if v == nil {
				return StringValue(""), nil
			}
			return StringValue(v.Text), nil
		case *ua.QualifiedName:
			if v == nil {
				return StringValue(""), nil
			}
			return StringValue(v.Name), nil
		case *ua.NodeID:
			if v == nil {
				return StringValue(""), nil
			}
			return StringValue(v.String()), nil
		case fmt.Stringer:
			return StringValue(v.String()), nil
		default:
			if value != nil {
				return StringValue(fmt.Sprint(value)), nil
			}
		}
	default:
		switch v := value.(type) {
		case float32:
			return NumberValue(float64(v)), nil
		case float64:
			return NumberValue(v), nil
		case int8:
			return NumberValue(float64(v)), nil
		case int16:
			return NumberValue(float64(v)), nil
		case int32:
			return NumberValue(float64(v)), nil
		case int64:
			return NumberValue(float64(v)), nil
		case uint8:
			return NumberValue(float64(v)), nil
		case uint16:
			return NumberValue(float64(v)), nil
		case uint32:
			return NumberValue(float64(v)), nil
		case uint64:
			return NumberValue(float64(v)), nil
		case bool:
			if v {
				return NumberValue(1), nil
			}
			return NumberValue(0), nil
		}
	}
	return Value{}, fmt.Errorf("unexpected value %T for %s", value, dataType)
}
