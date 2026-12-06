package northbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eclipse/paho.mqtt.golang"
	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

// Official Sparkplug B v1.0 DataType enum values (Eclipse Tahu sparkplug_b.proto).
const (
	spbInt8    = 1
	spbInt16   = 2
	spbInt32   = 3
	spbInt64   = 4
	spbUInt8   = 5
	spbUInt16  = 6
	spbUInt32  = 7
	spbUInt64  = 8
	spbFloat   = 9
	spbDouble  = 10
	spbBoolean = 11
	spbString  = 12
)

type Config struct {
	Enabled                                      bool
	URL, Username, Password, GroupID, EdgeNodeID string
	DataFlushMs                                  int
	LegacyCmdTopic                               bool
	CACert                                       string
	ClientCert                                   string
	ClientKey                                    string
	InsecureSkipVerify                           bool
}
type Status struct {
	Connected     bool   `json:"connected"`
	BDSeq         uint64 `json:"bdSeq"`
	Seq           uint64 `json:"seq"`
	Queued        int    `json:"queued"`
	Dropped       int    `json:"dropped"`
	Published     int    `json:"published"`
	LastPublishAt int64  `json:"lastPublishAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
}
type Publisher struct {
	mu sync.Mutex
	// model 是当前生效的北向配置与点表，整体替换（C5），读取无需加锁。
	model     atomic.Pointer[model]
	reconfMu  sync.Mutex
	stateFile string
	// state 非空时离线队列逐条写 SQLite、序号写 kv 表（G4）；原实现每条消息、每次 seq++ 都重写整个文件
	state     *db.Batch
	nextID    int64
	client    mqtt.Client
	status    Status
	queue     []queuedMessage
	OnCommand func(string, any) error

	// Async per-channel batching buffer honoring Config.DataFlushMs.
	pendingMu  sync.Mutex
	pending    map[string]map[string]metric // channelID -> metricName -> latest metric
	flushStop  context.CancelFunc
	flushDone  chan struct{}
}

type model struct {
	cfg      Config
	channels []acquisition.Channel
	tags     []acquisition.Tag
}

func (p *Publisher) current() *model { return p.model.Load() }

// ConfigFromRaw 从 config.json 的 northbound 节解析配置，缺省值与旧版一致。
func ConfigFromRaw(root any) Config {
	values, _ := root.(map[string]any)
	str := func(key, fallback string) string {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
		return fallback
	}
	enabled, _ := values["enabled"].(bool)
	legacyCmd, _ := values["legacyCmdTopic"].(bool)
	insecureSkip, _ := values["insecureSkipVerify"].(bool)
	flush := 1000
	if value, ok := values["dataFlushMs"].(float64); ok && value > 0 {
		flush = int(value)
	}
	return Config{
		Enabled:            enabled,
		URL:                str("url", "mqtt://127.0.0.1:1883"),
		Username:           str("username", ""),
		Password:           str("password", ""),
		GroupID:            str("groupId", "Factory"),
		EdgeNodeID:         str("edgeNodeId", "FB_Edge_GW01"),
		DataFlushMs:        flush,
		LegacyCmdTopic:     legacyCmd,
		CACert:             str("caCert", ""),
		ClientCert:         str("clientCert", ""),
		ClientKey:          str("clientKey", ""),
		InsecureSkipVerify: insecureSkip,
	}
}

// TagByName 按名称查找当前点表中的位号，供 MQTT 下发命令使用。
func (p *Publisher) TagByName(name string) (acquisition.Tag, bool) {
	for _, tag := range p.current().tags {
		if tag.Name == name {
			return tag, true
		}
	}
	return acquisition.Tag{}, false
}

// SetModel 替换通道与位号（配置变更后调用），连接不中断；点表有变化时重发 BIRTH。
func (p *Publisher) SetModel(channels []acquisition.Channel, tags []acquisition.Tag) {
	p.reconfMu.Lock()
	defer p.reconfMu.Unlock()
	old := p.current()
	if reflect.DeepEqual(old.channels, channels) && reflect.DeepEqual(old.tags, tags) {
		return
	}
	p.model.Store(&model{cfg: old.cfg, channels: channels, tags: tags})
	if p.Status().Connected {
		p.publishBirths()
	}
}

// Reconfigure 应用新的北向配置（C5），不需要重启网关。
// 连接相关字段（地址、账号、组/节点 ID、启用）变化时断开并按新配置重连；否则只替换配置并更新刷新周期。
// 返回是否重连。
func (p *Publisher) Reconfigure(cfg Config) bool {
	p.reconfMu.Lock()
	defer p.reconfMu.Unlock()
	old := p.current()
	if old.cfg == cfg {
		return false
	}
	reconnect := connectionKey(old.cfg) != connectionKey(cfg)
	if reconnect {
		p.Stop()
	}
	p.model.Store(&model{cfg: cfg, channels: old.channels, tags: old.tags})
	if reconnect {
		p.Start()
	} else if old.cfg.DataFlushMs != cfg.DataFlushMs && cfg.Enabled {
		p.stopFlushLoop()
		p.startFlushLoop()
	}
	return reconnect
}

func connectionKey(c Config) Config {
	c.DataFlushMs = 0
	if !c.Enabled {
		return Config{}
	}
	return c
}

type queuedMessage struct {
	id      int64
	Topic   string `json:"topic"`
	Payload []byte `json:"payload"`
	Retain  bool   `json:"retain,omitempty"`
}

func New(cfg Config, stateFile string, channels []acquisition.Channel, tags []acquisition.Tag) *Publisher {
	p := &Publisher{
		stateFile: stateFile,
		pending:   make(map[string]map[string]metric),
	}
	p.model.Store(&model{cfg: cfg, channels: channels, tags: tags})
	p.load()
	return p
}

// NewDB 使用 SQLite 持久化队列与序号；库中无状态且存在旧 northbound.json 时导入一次并改名为 .migrated。
func NewDB(cfg Config, database *db.DB, batch *db.Batch, legacyFile string, channels []acquisition.Channel, tags []acquisition.Tag) *Publisher {
	p := &Publisher{
		state:   batch,
		pending: make(map[string]map[string]metric),
	}
	p.model.Store(&model{cfg: cfg, channels: channels, tags: tags})
	var raw string
	if database.QueryRow(`SELECT value FROM kv WHERE key = 'northbound.state'`).Scan(&raw) == nil {
		var counters struct {
			BDSeq, Seq uint64
			Dropped    int
		}
		if json.Unmarshal([]byte(raw), &counters) == nil {
			p.status.BDSeq, p.status.Seq, p.status.Dropped = counters.BDSeq, counters.Seq, counters.Dropped
		}
		rows, err := database.Query(`SELECT id, topic, payload, retain FROM northbound_queue ORDER BY id`)
		if err == nil {
			for rows.Next() {
				var item queuedMessage
				var retain int
				if rows.Scan(&item.id, &item.Topic, &item.Payload, &retain) == nil {
					item.Retain = retain == 1
					p.queue = append(p.queue, item)
				}
			}
			rows.Close()
		}
		p.nextID, _ = database.NextID(context.Background(), "northbound_queue")
		return p
	}
	if legacyFile != "" {
		p.stateFile = legacyFile
		p.load()
		p.stateFile = ""
		// 旧队列里存在 payload 为 null 的条目（实测 622 条中 614 条），发出去是空帧，导入时丢弃
		kept := p.queue[:0]
		for _, item := range p.queue {
			if len(item.Payload) == 0 {
				p.status.Dropped++
				continue
			}
			p.nextID++
			item.id = p.nextID
			p.insertLocked(item)
			kept = append(kept, item)
		}
		p.queue = kept
	}
	p.saveCountersLocked()
	if batch.Flush(context.Background()) == nil && legacyFile != "" {
		if _, err := os.Stat(legacyFile); err == nil {
			_ = os.Rename(legacyFile, legacyFile+".migrated")
		}
	}
	return p
}

func (p *Publisher) insertLocked(item queuedMessage) {
	p.state.Exec(`INSERT INTO northbound_queue(id, topic, payload, retain) VALUES (?, ?, ?, ?)`, item.id, item.Topic, item.Payload, boolInt(item.Retain))
}

func (p *Publisher) saveCountersLocked() {
	b, _ := json.Marshal(struct {
		BDSeq, Seq uint64
		Dropped    int
	}{p.status.BDSeq, p.status.Seq, p.status.Dropped})
	p.state.Exec(`INSERT INTO kv(key, value) VALUES ('northbound.state', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(b))
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
func (p *Publisher) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.status
	s.Queued = len(p.queue)
	return s
}

func (p *Publisher) Start() {
	if cfg := p.current().cfg; !cfg.Enabled || cfg.URL == "" {
		return
	}
	p.startFlushLoop()
	p.connect()
}

func (p *Publisher) Stop() {
	p.stopFlushLoop()
	p.FlushPending()
	p.mu.Lock()
	client := p.client
	p.client = nil
	p.status.Connected = false
	p.mu.Unlock()
	if client != nil {
		// 未连上时也要 Disconnect，否则自动重连协程会继续用旧地址重试。
		client.Disconnect(100)
	}
}

func (p *Publisher) startFlushLoop() {
	p.mu.Lock()
	if p.flushStop != nil {
		p.mu.Unlock()
		return
	}
	ms := p.current().cfg.DataFlushMs
	if ms < 50 {
		ms = 50
	}
	if ms > 60000 {
		ms = 60000
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.flushStop = cancel
	p.flushDone = done
	p.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(ms) * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.FlushPending()
			}
		}
	}()
}

func (p *Publisher) stopFlushLoop() {
	p.mu.Lock()
	cancel, done := p.flushStop, p.flushDone
	p.flushStop = nil
	p.flushDone = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
		if done != nil {
			<-done
		}
	}
}

func (p *Publisher) Rebirth() { p.publishBirths() }

func (p *Publisher) connect() {
	cfg := p.current().cfg
	p.mu.Lock()
	p.status.BDSeq++
	bd := p.status.BDSeq
	p.persistLocked()
	p.mu.Unlock()
	will := encodePayload(uint64(time.Now().UnixMilli()), []metric{{Name: "bdSeq", Timestamp: time.Now().UnixMilli(), DataType: spbUInt64, Value: float64(bd)}}, 0)
	brokerURL := normalizeBrokerURL(cfg.URL)
	opts := mqtt.NewClientOptions().AddBroker(brokerURL).SetClientID(fmt.Sprintf("%s_%d", cfg.EdgeNodeID, os.Getpid())).SetCleanSession(true).SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(5 * time.Second)
	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
		opts.SetPassword(cfg.Password)
	}
	if tlsCfg, err := buildTLSConfig(cfg, brokerURL); err != nil {
		p.mu.Lock()
		p.status.Connected = false
		p.status.LastError = "TLS config: " + err.Error()
		p.mu.Unlock()
		return
	} else if tlsCfg != nil {
		opts.SetTLSConfig(tlsCfg)
	}
	opts.SetWill(topic(cfg, "NDEATH", ""), string(will), 1, false)
	opts.OnConnect = func(client mqtt.Client) {
		p.mu.Lock()
		if p.client != client { // 已被 Reconfigure/Stop 替换的旧连接
			p.mu.Unlock()
			client.Disconnect(0)
			return
		}
		p.status.Connected = true
		p.status.LastError = ""
		p.mu.Unlock()
		client.Subscribe(fmt.Sprintf("spBv1.0/%s/STATE/+", cfg.GroupID), 1, p.handleMessage)
		client.Subscribe(fmt.Sprintf("spBv1.0/%s/NCMD/%s", cfg.GroupID, cfg.EdgeNodeID), 1, p.handleMessage)
		client.Subscribe(fmt.Sprintf("spBv1.0/%s/DCMD/%s/+", cfg.GroupID, cfg.EdgeNodeID), 1, p.handleMessage)
		if cfg.LegacyCmdTopic {
			client.Subscribe(fmt.Sprintf("spBv1.0/%s/CMD/%s/#", cfg.GroupID, cfg.EdgeNodeID), 1, p.handleMessage)
		}
		p.publishBirths()
		p.flush()
	}
	opts.OnConnectionLost = func(lost mqtt.Client, err error) {
		p.mu.Lock()
		if p.client != lost {
			p.mu.Unlock()
			return
		}
		p.status.Connected = false
		if err != nil {
			p.status.LastError = err.Error()
		}
		p.mu.Unlock()
	}
	opts.SetConnectTimeout(5 * time.Second)
	client := mqtt.NewClient(opts)
	p.mu.Lock()
	p.client = client
	p.mu.Unlock()
	go func() {
		token := client.Connect()
		if token.Wait() && token.Error() != nil {
			p.mu.Lock()
			if p.client != client {
				p.mu.Unlock()
				return
			}
			p.status.LastError = token.Error().Error()
			p.status.Connected = false
			p.mu.Unlock()
		}
	}()
}

func normalizeBrokerURL(raw string) string {
	switch {
	case strings.HasPrefix(raw, "mqtt://"):
		return "tcp://" + strings.TrimPrefix(raw, "mqtt://")
	case strings.HasPrefix(raw, "mqtts://"):
		return "ssl://" + strings.TrimPrefix(raw, "mqtts://")
	case strings.HasPrefix(raw, "tls://"):
		return "ssl://" + strings.TrimPrefix(raw, "tls://")
	default:
		return raw
	}
}

func loadPEMOrFile(input string) ([]byte, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, nil
	}
	if strings.Contains(trimmed, "-----BEGIN ") {
		return []byte(trimmed), nil
	}
	return os.ReadFile(trimmed)
}

func buildTLSConfig(cfg Config, brokerURL string) (*tls.Config, error) {
	lower := strings.ToLower(strings.TrimSpace(brokerURL))
	usesTLS := strings.HasPrefix(lower, "ssl://") || strings.HasPrefix(lower, "tls://") || strings.HasPrefix(lower, "wss://")
	hasCustom := strings.TrimSpace(cfg.CACert) != "" || strings.TrimSpace(cfg.ClientCert) != "" || strings.TrimSpace(cfg.ClientKey) != "" || cfg.InsecureSkipVerify
	if !usesTLS && !hasCustom {
		return nil, nil
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.InsecureSkipVerify, //nolint:gosec // Explicit operator opt-in for private/self-signed brokers
	}
	if strings.TrimSpace(cfg.CACert) != "" {
		caPEM, err := loadPEMOrFile(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("read caCert: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("invalid PEM in caCert")
		}
		tlsCfg.RootCAs = pool
	}
	hasCert := strings.TrimSpace(cfg.ClientCert) != ""
	hasKey := strings.TrimSpace(cfg.ClientKey) != ""
	if hasCert != hasKey {
		return nil, fmt.Errorf("clientCert and clientKey must be set together for mTLS")
	}
	if hasCert && hasKey {
		certPEM, err := loadPEMOrFile(cfg.ClientCert)
		if err != nil {
			return nil, fmt.Errorf("read clientCert: %w", err)
		}
		keyPEM, err := loadPEMOrFile(cfg.ClientKey)
		if err != nil {
			return nil, fmt.Errorf("read clientKey: %w", err)
		}
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("load mTLS key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{pair}
	}
	return tlsCfg, nil
}

func (p *Publisher) handleMessage(_ mqtt.Client, message mqtt.Message) {
	var state struct {
		Cmd string `json:"cmd"`
	}
	if json.Unmarshal(message.Payload(), &state) == nil && state.Cmd == "REBIRTH" {
		p.publishBirths()
		return
	}
	var command struct {
		Name  string `json:"name"`
		Value any    `json:"value"`
	}
	if json.Unmarshal(message.Payload(), &command) == nil && command.Name != "" && p.OnCommand != nil {
		_ = p.OnCommand(command.Name, command.Value)
		return
	}
	metrics := decodeCommandMetrics(message.Payload())
	for _, item := range metrics {
		if item.Name == "Node Control/Rebirth" {
			if b, ok := item.Value.(bool); ok && b {
				p.publishBirths()
				continue
			}
		}
		if p.OnCommand != nil && item.Name != "" && item.Value != nil {
			_ = p.OnCommand(item.Name, item.Value)
		}
	}
}

// PublishSample enqueues a tag update into the non-blocking per-channel batch buffer.
// Samples are coalesced per tag and packed into multi-metric DDATA frames every DataFlushMs.
func (p *Publisher) PublishSample(sample acquisition.Sample) {
	m := p.current()
	if !m.cfg.Enabled {
		return
	}
	var value any
	if sample.Value.Number != nil {
		value = *sample.Value.Number
	} else if sample.Value.Bool != nil {
		value = *sample.Value.Bool
	} else if sample.Value.String != nil {
		value = *sample.Value.String
	} else {
		return
	}
	var tag acquisition.Tag
	for _, item := range m.tags {
		if item.ID == sample.TagID {
			tag = item
			break
		}
	}
	if tag.ID == "" {
		return
	}
	chID := channelName(m.channels, tag.ChannelID)
	p.pendingMu.Lock()
	if p.pending == nil {
		p.pending = make(map[string]map[string]metric)
	}
	bucket := p.pending[chID]
	if bucket == nil {
		bucket = make(map[string]metric)
		p.pending[chID] = bucket
	}
	bucket[tag.Name] = metric{
		Name:      tag.Name,
		Timestamp: sample.SampledAt,
		DataType:  dataType(tag.DataType),
		Value:     value,
	}
	p.pendingMu.Unlock()
}

// FlushPending packs and publishes/queues all buffered per-channel metrics as multi-metric DDATA frames.
func (p *Publisher) FlushPending() {
	m := p.current()
	if !m.cfg.Enabled {
		return
	}
	p.pendingMu.Lock()
	if len(p.pending) == 0 {
		p.pendingMu.Unlock()
		return
	}
	snapshot := p.pending
	p.pending = make(map[string]map[string]metric)
	p.pendingMu.Unlock()

	channels := make([]string, 0, len(snapshot))
	for chID := range snapshot {
		channels = append(channels, chID)
	}
	sort.Strings(channels)

	now := uint64(time.Now().UnixMilli())
	for _, chID := range channels {
		bucket := snapshot[chID]
		if len(bucket) == 0 {
			continue
		}
		names := make([]string, 0, len(bucket))
		for name := range bucket {
			names = append(names, name)
		}
		sort.Strings(names)
		metrics := make([]metric, 0, len(names))
		for _, name := range names {
			metrics = append(metrics, bucket[name])
		}
		data := encodePayload(now, metrics, p.nextSeq())
		p.publishOrQueue(topic(m.cfg, "DDATA", chID), data)
	}
}

// PublishDeviceDeath emits a Sparkplug B DDEATH certificate when a southbound channel goes offline.
func (p *Publisher) PublishDeviceDeath(channelID string) {
	m := p.current()
	if !m.cfg.Enabled || channelID == "" {
		return
	}
	payload := encodePayload(uint64(time.Now().UnixMilli()), nil, p.nextSeq())
	p.publishOrQueue(topic(m.cfg, "DDEATH", channelName(m.channels, channelID)), payload)
}

// PublishDeviceBirth emits a Sparkplug B DBIRTH certificate for a single channel coming online.
func (p *Publisher) PublishDeviceBirth(channelID string) {
	m := p.current()
	if !m.cfg.Enabled || channelID == "" {
		return
	}
	now := time.Now().UnixMilli()
	var metrics []metric
	for _, tag := range m.tags {
		if tag.ChannelID == channelID {
			metrics = append(metrics, metric{Name: tag.Name, Timestamp: now, DataType: dataType(tag.DataType), Value: defaultValueForType(tag.DataType)})
		}
	}
	if len(metrics) == 0 {
		return
	}
	p.publishOrQueue(topic(m.cfg, "DBIRTH", channelName(m.channels, channelID)), encodePayload(uint64(now), metrics, p.nextSeq()))
}

func (p *Publisher) PublishShadow(snapshot any) {
	cfg := p.current().cfg
	if !cfg.Enabled {
		return
	}
	payload, err := json.Marshal(map[string]any{"ts": time.Now().UnixMilli(), "shadow": snapshot})
	if err != nil {
		return
	}
	p.publishOrQueueRetained(fmt.Sprintf("%s/shadow/%s", cfg.GroupID, cfg.EdgeNodeID), payload)
}

func (p *Publisher) publishBirths() {
	m := p.current()
	if !m.cfg.Enabled {
		return
	}
	now := time.Now().UnixMilli()
	// Sparkplug B v1.0 requires NBIRTH seq = 0.
	nbSeq := p.resetSeqForBirth()
	nb := encodePayload(uint64(now), []metric{
		{Name: "Node Control/Rebirth", Timestamp: now, DataType: spbBoolean, Value: false},
		{Name: "bdSeq", Timestamp: now, DataType: spbUInt64, Value: float64(p.Status().BDSeq)},
	}, nbSeq)
	p.publishOrQueue(topic(m.cfg, "NBIRTH", ""), nb)
	for _, channel := range m.channels {
		if !channel.Enabled {
			continue
		}
		var metrics []metric
		for _, tag := range m.tags {
			if tag.ChannelID == channel.ID {
				metrics = append(metrics, metric{Name: tag.Name, Timestamp: now, DataType: dataType(tag.DataType), Value: defaultValueForType(tag.DataType)})
			}
		}
		if len(metrics) > 0 {
			p.publishOrQueue(topic(m.cfg, "DBIRTH", channel.ID), encodePayload(uint64(now), metrics, p.nextSeq()))
		}
	}
}

func defaultValueForType(t string) any {
	switch t {
	case "Bool":
		return false
	case "String":
		return ""
	default:
		return float64(0)
	}
}

func (p *Publisher) resetSeqForBirth() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status.Seq = 0
	p.persistLocked()
	return 0
}

func (p *Publisher) nextSeq() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status.Seq = (p.status.Seq + 1) % 256
	p.persistLocked()
	return p.status.Seq
}

func (p *Publisher) publishOrQueue(topicName string, payload []byte) {
	p.publishOrQueueWithRetain(topicName, payload, false)
}

func (p *Publisher) publishOrQueueRetained(topicName string, payload []byte) {
	p.publishOrQueueWithRetain(topicName, payload, true)
}

func (p *Publisher) publishOrQueueWithRetain(topicName string, payload []byte, retain bool) {
	p.mu.Lock()
	client := p.client
	connected := p.status.Connected && client != nil && client.IsConnected()
	p.mu.Unlock()
	if connected {
		token := client.Publish(topicName, 0, retain, payload)
		if token.WaitTimeout(5*time.Second) && token.Error() == nil {
			p.recordPublished()
			return
		}
	}
	p.mu.Lock()
	if isCoalescibleTopic(topicName) {
		for i := range p.queue {
			if p.queue[i].Topic == topicName {
				merged := payload
				if strings.Contains(topicName, "/DDATA/") {
					if m, ok := mergeDDATAPayloads(p.queue[i].Payload, payload); ok {
						merged = m
					}
				}
				p.queue[i].Payload = merged
				p.queue[i].Retain = retain
				if p.state != nil {
					p.state.Exec(`UPDATE northbound_queue SET payload = ?, retain = ? WHERE id = ?`, merged, boolInt(retain), p.queue[i].id)
				} else {
					p.persistLocked()
				}
				p.mu.Unlock()
				return
			}
		}
	}
	if len(p.queue) >= 10000 {
		if p.state != nil {
			p.state.Exec(`DELETE FROM northbound_queue WHERE id = ?`, p.queue[0].id)
		}
		p.queue = p.queue[1:]
		p.status.Dropped++
	}
	p.nextID++
	item := queuedMessage{id: p.nextID, Topic: topicName, Payload: payload, Retain: retain}
	p.queue = append(p.queue, item)
	if p.state != nil {
		p.insertLocked(item)
		p.saveCountersLocked()
	} else {
		p.persistLocked()
	}
	p.mu.Unlock()
}

// mergeDDATAPayloads merges two Sparkplug B DDATA protobuf payloads for the same device
// so offline updates for different tags on the same channel do not overwrite each other.
// Returns (nil, false) if either payload is not a valid Sparkplug B metric payload.
func mergeDDATAPayloads(oldRaw, newRaw []byte) ([]byte, bool) {
	oldMetrics, ok1 := decodeMetricsFull(oldRaw)
	newMetrics, ok2 := decodeMetricsFull(newRaw)
	if !ok1 || !ok2 || len(oldMetrics) == 0 || len(newMetrics) == 0 {
		return nil, false
	}
	byName := make(map[string]metric, len(oldMetrics)+len(newMetrics))
	for _, m := range oldMetrics {
		byName[m.Name] = m
	}
	for _, m := range newMetrics {
		byName[m.Name] = m
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	merged := make([]metric, 0, len(names))
	for _, name := range names {
		merged = append(merged, byName[name])
	}
	seq := extractPayloadSeq(newRaw)
	return encodePayload(uint64(time.Now().UnixMilli()), merged, seq), true
}

// DDATA and BIRTH messages describe the latest state for a topic. Keeping only
// the newest pending payload (with metric-level merge for DDATA) prevents a broker
// outage or repeated REBIRTH from turning the durable queue into an unbounded history.
func isCoalescibleTopic(topicName string) bool {
	return strings.Contains(topicName, "/DDATA/") ||
		strings.Contains(topicName, "/NBIRTH/") ||
		strings.Contains(topicName, "/DBIRTH/") ||
		strings.Contains(topicName, "/shadow/")
}

func (p *Publisher) flush() {
	p.mu.Lock()
	client := p.client
	queue := append([]queuedMessage(nil), p.queue...)
	p.mu.Unlock()
	if client == nil || !p.Status().Connected {
		return
	}
	for _, item := range queue {
		token := client.Publish(item.Topic, 0, item.Retain, item.Payload)
		if !token.WaitTimeout(5*time.Second) || token.Error() != nil {
			return
		}
		p.mu.Lock()
		// 按 id 出队：发送期间队首可能已因溢出被丢弃，或被合并更新
		for len(p.queue) > 0 && p.queue[0].id <= item.id {
			p.queue = p.queue[1:]
		}
		if p.state != nil {
			p.state.Exec(`DELETE FROM northbound_queue WHERE id <= ?`, item.id)
		} else {
			p.persistLocked()
		}
		p.mu.Unlock()
		p.recordPublished()
	}
}
func (p *Publisher) recordPublished() {
	p.mu.Lock()
	p.status.Published++
	p.status.LastPublishAt = time.Now().UnixMilli()
	p.mu.Unlock()
}
func (p *Publisher) load() {
	b, err := os.ReadFile(p.stateFile)
	if err != nil {
		return
	}
	var state struct {
		BDSeq, Seq uint64
		Queue      []queuedMessage
		Dropped    int
	}
	if json.Unmarshal(b, &state) == nil {
		p.status.BDSeq, p.status.Seq, p.status.Dropped, p.queue = state.BDSeq, state.Seq, state.Dropped, state.Queue
		for i := range p.queue {
			p.nextID++
			p.queue[i].id = p.nextID
		}
	}
}
func (p *Publisher) persistLocked() {
	if p.state != nil {
		p.saveCountersLocked()
		return
	}
	if p.stateFile == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p.stateFile), 0o750)
	b, _ := json.Marshal(struct {
		BDSeq, Seq uint64
		Queue      []queuedMessage
		Dropped    int
	}{p.status.BDSeq, p.status.Seq, p.queue, p.status.Dropped})
	_ = os.WriteFile(p.stateFile, b, 0o640)
}

type metric struct {
	Name      string
	Timestamp int64
	DataType  int
	Value     any
}

func topic(c Config, kind, device string) string {
	base := fmt.Sprintf("spBv1.0/%s/%s/%s", c.GroupID, kind, c.EdgeNodeID)
	if device != "" {
		return base + "/" + device
	}
	return base
}
func channelName(channels []acquisition.Channel, id string) string {
	for _, c := range channels {
		if c.ID == id {
			return c.ID
		}
	}
	return id
}
func dataType(t string) int {
	switch t {
	case "Bool":
		return spbBoolean
	case "String":
		return spbString
	case "Double":
		return spbDouble
	case "Float":
		return spbFloat
	case "Int16":
		return spbInt16
	case "Int32":
		return spbInt32
	case "UInt16":
		return spbUInt16
	default:
		return spbDouble
	}
}
func encodePayload(timestamp uint64, metrics []metric, seq uint64) []byte {
	out := appendVarint(nil, 1<<3|0, timestamp)
	for _, m := range metrics {
		encoded := encodeMetric(m)
		out = append(out, fieldBytes(2, encoded)...)
	}
	return appendVarint(out, 3<<3|0, seq)
}

// encodeMetric encodes a Sparkplug B v1.0 Payload.Metric message using official proto field tags:
// name=1, timestamp=3, datatype=4, int_value=10, long_value=11, float_value=12, double_value=13,
// boolean_value=14, string_value=15.
func encodeMetric(m metric) []byte {
	out := fieldString(1, m.Name)
	out = appendVarint(out, 3<<3|0, uint64(m.Timestamp))
	out = appendVarint(out, 4<<3|0, uint64(m.DataType))
	switch v := m.Value.(type) {
	case bool:
		out = appendVarint(out, 14<<3|0, boolNum(v))
	case string:
		out = append(out, fieldString(15, v)...)
	case float64:
		switch m.DataType {
		case spbFloat:
			b := make([]byte, 4)
			binary.LittleEndian.PutUint32(b, math.Float32bits(float32(v)))
			out = appendUvarint(out, 12<<3|5)
			out = append(out, b...)
		case spbDouble:
			b := make([]byte, 8)
			binary.LittleEndian.PutUint64(b, math.Float64bits(v))
			out = appendUvarint(out, 13<<3|1)
			out = append(out, b...)
		case spbInt64, spbUInt64:
			out = appendVarint(out, 11<<3|0, uint64(v))
		default:
			out = appendVarint(out, 10<<3|0, uint64(uint32(int32(v))))
		}
	}
	return out
}
func boolNum(v bool) uint64 {
	if v {
		return 1
	}
	return 0
}
func fieldString(field uint64, value string) []byte {
	b := []byte(value)
	out := appendVarint(nil, field<<3|2, uint64(len(b)))
	return append(out, b...)
}
func fieldBytes(field uint64, value []byte) []byte {
	out := appendVarint(nil, field<<3|2, uint64(len(value)))
	return append(out, value...)
}
func appendVarint(out []byte, field, value uint64) []byte {
	out = appendUvarint(out, field)
	return appendUvarint(out, value)
}
func appendUvarint(out []byte, value uint64) []byte {
	for value >= 128 {
		out = append(out, byte(value)|128)
		value >>= 7
	}
	return append(out, byte(value))
}

type commandMetric struct {
	Name  string
	Value any
}

func extractPayloadSeq(raw []byte) uint64 {
	for len(raw) > 0 {
		field, wire, n, ok := readProtoKey(raw)
		if !ok {
			return 0
		}
		raw = raw[n:]
		if wire == 0 {
			val, c, ok := readProtoVarint(raw)
			if !ok {
				return 0
			}
			if field == 3 {
				return val
			}
			raw = raw[c:]
			continue
		}
		c, ok := skipProtoValue(raw, wire)
		if !ok {
			return 0
		}
		raw = raw[c:]
	}
	return 0
}

func decodeMetricsFull(raw []byte) ([]metric, bool) {
	var result []metric
	for len(raw) > 0 {
		field, wire, n, ok := readProtoKey(raw)
		if !ok {
			return nil, false
		}
		raw = raw[n:]
		if wire == 2 {
			length, n, ok := readProtoVarint(raw)
			if !ok || length > uint64(len(raw)-n) {
				return nil, false
			}
			value := raw[n : n+int(length)]
			raw = raw[n+int(length):]
			if field == 2 {
				if m, ok := decodeMetricFull(value); ok {
					result = append(result, m)
				}
			}
			continue
		}
		n, ok = skipProtoValue(raw, wire)
		if !ok {
			return nil, false
		}
		raw = raw[n:]
	}
	return result, len(result) > 0
}

func decodeMetricFull(raw []byte) (metric, bool) {
	var m metric
	var intValue uint32
	var longValue uint64
	var boolValue bool
	var floatValue float32
	var doubleValue float64
	var stringValue string
	var hasValue bool
	var valueField uint64
	for len(raw) > 0 {
		field, wire, n, ok := readProtoKey(raw)
		if !ok {
			return metric{}, false
		}
		raw = raw[n:]
		switch wire {
		case 0:
			value, consumed, ok := readProtoVarint(raw)
			if !ok {
				return metric{}, false
			}
			raw = raw[consumed:]
			switch field {
			case 3:
				m.Timestamp = int64(value)
			case 4:
				m.DataType = int(value)
			case 10:
				intValue, hasValue, valueField = uint32(value), true, 10
			case 11:
				longValue, hasValue, valueField = value, true, 11
			case 14:
				boolValue, hasValue, valueField = value != 0, true, 14
			}
		case 1:
			if len(raw) < 8 {
				return metric{}, false
			}
			if field == 13 {
				doubleValue, hasValue, valueField = math.Float64frombits(binary.LittleEndian.Uint64(raw)), true, 13
			}
			raw = raw[8:]
		case 5:
			if len(raw) < 4 {
				return metric{}, false
			}
			if field == 12 {
				floatValue, hasValue, valueField = math.Float32frombits(binary.LittleEndian.Uint32(raw)), true, 12
			}
			raw = raw[4:]
		case 2:
			length, consumed, ok := readProtoVarint(raw)
			if !ok || length > uint64(len(raw)-consumed) {
				return metric{}, false
			}
			value := raw[consumed : consumed+int(length)]
			raw = raw[consumed+int(length):]
			if field == 1 {
				m.Name = string(value)
			} else if field == 15 {
				stringValue, hasValue, valueField = string(value), true, 15
			}
		default:
			return metric{}, false
		}
	}
	if m.Name == "" || !hasValue {
		return metric{}, false
	}
	switch valueField {
	case 12:
		m.Value = float64(floatValue)
	case 13:
		m.Value = doubleValue
	case 14:
		m.Value = boolValue
	case 15:
		m.Value = stringValue
	case 11:
		if m.DataType == spbInt64 {
			m.Value = float64(int64(longValue))
		} else {
			m.Value = float64(longValue)
		}
	case 10:
		if m.DataType == spbUInt8 || m.DataType == spbUInt16 || m.DataType == spbUInt32 {
			m.Value = float64(intValue)
		} else {
			m.Value = float64(int32(intValue))
		}
	}
	return m, true
}

// decodeCommandMetrics decodes the Sparkplug B v1.0 Payload/Metric subset used by
// NCMD/DCMD messages. It skips unknown protobuf fields so newer Sparkplug producers
// remain interoperable.
func decodeCommandMetrics(raw []byte) []commandMetric {
	metrics, _ := decodeMetricsFull(raw)
	result := make([]commandMetric, 0, len(metrics))
	for _, m := range metrics {
		result = append(result, commandMetric{Name: m.Name, Value: m.Value})
	}
	return result
}

func readProtoKey(raw []byte) (field uint64, wire byte, consumed int, ok bool) {
	value, consumed, ok := readProtoVarint(raw)
	if !ok || value>>3 == 0 {
		return 0, 0, 0, false
	}
	return value >> 3, byte(value & 7), consumed, true
}

func readProtoVarint(raw []byte) (uint64, int, bool) {
	var value uint64
	for i, b := range raw {
		if i == 10 {
			return 0, 0, false
		}
		value |= uint64(b&127) << (7 * i)
		if b < 128 {
			return value, i + 1, true
		}
	}
	return 0, 0, false
}

func skipProtoValue(raw []byte, wire byte) (int, bool) {
	switch wire {
	case 0:
		_, n, ok := readProtoVarint(raw)
		return n, ok
	case 1:
		return 8, len(raw) >= 8
	case 2:
		length, n, ok := readProtoVarint(raw)
		if !ok || length > uint64(len(raw)-n) {
			return 0, false
		}
		return n + int(length), true
	case 5:
		return 4, len(raw) >= 4
	default:
		return 0, false
	}
}
