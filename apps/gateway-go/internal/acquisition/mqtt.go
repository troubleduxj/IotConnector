package acquisition

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type mqttLatestEntry struct {
	value      Value
	receivedAt int64
}

type mqttDriver struct {
	channel   Channel
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)

	mu     sync.RWMutex
	latest map[string]mqttLatestEntry
	client mqtt.Client
	cancel context.CancelFunc
	done   chan struct{}
}

func newMQTTDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	return &mqttDriver{channel: channel, tags: tags, publish: publish, setStatus: setStatus, latest: make(map[string]mqttLatestEntry)}
}

func (d *mqttDriver) brokerURL() string {
	host := strings.TrimSpace(d.channel.Host)
	if strings.Contains(host, "://") {
		return host
	}
	scheme := "tcp"
	if d.channel.Params != nil {
		if useTLS, ok := d.channel.Params["tls"].(bool); ok && useTLS {
			scheme = "ssl"
		}
	}
	if d.channel.Port == 8883 {
		scheme = "ssl"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, d.channel.Port)
}

func (d *mqttDriver) newClientOptions(broker string) *mqtt.ClientOptions {
	opts := mqtt.NewClientOptions().AddBroker(broker).SetClientID("factorybridge-" + d.channel.ID)
	opts.SetAutoReconnect(true).SetConnectRetry(true).SetConnectRetryInterval(2 * time.Second)
	if strings.HasPrefix(broker, "ssl://") || strings.HasPrefix(broker, "mqtts://") || strings.HasPrefix(broker, "tls://") {
		opts.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	if d.channel.Params != nil {
		if username, ok := d.channel.Params["username"].(string); ok && username != "" {
			opts.SetUsername(username)
		}
		if password, ok := d.channel.Params["password"].(string); ok && password != "" {
			opts.SetPassword(password)
		}
	}
	return opts
}

func (d *mqttDriver) Start(parent context.Context) error {
	d.mu.Lock()
	if d.cancel != nil {
		d.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()

	broker := d.brokerURL()
	opts := d.newClientOptions(broker)
	opts.OnConnect = func(client mqtt.Client) {
		subscribed := map[string]bool{}
		for _, tag := range d.tags {
			if tag.Address == "" || subscribed[tag.Address] {
				continue
			}
			subscribed[tag.Address] = true
			client.Subscribe(tag.Address, 0, d.onMessage)
		}
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "connecting", Detail: "MQTT connected; waiting for samples"})
	}
	opts.OnConnectionLost = func(_ mqtt.Client, err error) {
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "offline", Detail: "MQTT connection lost: " + err.Error()})
	}
	client := mqtt.NewClient(opts)
	d.mu.Lock()
	d.client = client
	d.mu.Unlock()
	// Non-blocking connect with Paho SetConnectRetry(true): if broker is down at
	// gateway boot, the channel keeps retrying in the background instead of dying permanently.
	client.Connect()
	go d.loop(ctx)
	return nil
}

func (d *mqttDriver) Stop(ctx context.Context) error {
	d.mu.Lock()
	cancel, done, client := d.cancel, d.done, d.client
	d.cancel, d.client = nil, nil
	d.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if client != nil {
		client.Disconnect(250)
	}
	select {
	case <-done:
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "disabled", Detail: "stopped"})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *mqttDriver) staleThresholdMs() int64 {
	pollMs := int64(d.channel.PollIntervalMs)
	if pollMs < 1000 {
		pollMs = 1000
	}
	threshold := pollMs * 5
	if threshold < 30_000 {
		threshold = 30_000
	}
	return threshold
}

func (d *mqttDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	d.mu.RLock()
	values := make(map[string]mqttLatestEntry, len(d.latest))
	for id, entry := range d.latest {
		values[id] = entry
	}
	d.mu.RUnlock()
	if len(values) == 0 {
		return nil, fmt.Errorf("MQTT has not received a sample")
	}
	now := time.Now().UnixMilli()
	staleMs := d.staleThresholdMs()
	result := make([]Sample, 0, len(tags))
	for _, tag := range tags {
		if entry, ok := values[tag.ID]; ok {
			quality := QualityGood
			if entry.receivedAt > 0 && now-entry.receivedAt > staleMs {
				quality = QualityUncertain
			}
			result = append(result, Sample{TagID: tag.ID, Value: entry.value, Quality: quality, SampledAt: now, ReceivedAt: now})
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("MQTT has no values for configured topics")
	}
	return result, nil
}

func (d *mqttDriver) Write(ctx context.Context, tag Tag, value Value) error {
	d.mu.RLock()
	client := d.client
	d.mu.RUnlock()
	if client == nil || !client.IsConnected() {
		return fmt.Errorf("MQTT is not connected")
	}
	payload := valueToJSON(value)
	token := client.Publish(tag.Address, 0, false, payload)
	if !token.WaitTimeout(3 * time.Second) {
		return fmt.Errorf("MQTT publish timeout")
	}
	return token.Error()
}

func (d *mqttDriver) Test(ctx context.Context, tags []Tag) error {
	broker := d.brokerURL()
	opts := d.newClientOptions(broker).SetClientID("factorybridge-test-" + d.channel.ID).SetConnectRetry(false).SetAutoReconnect(false)
	client := mqtt.NewClient(opts)
	token := client.Connect()
	timeout := 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	if !token.WaitTimeout(timeout) {
		return fmt.Errorf("MQTT connect timeout %s", broker)
	}
	if err := token.Error(); err != nil {
		return fmt.Errorf("MQTT connect %s: %w", broker, err)
	}
	client.Disconnect(100)
	return nil
}

func (d *mqttDriver) loop(ctx context.Context) {
	defer close(d.done)
	interval := time.Duration(d.channel.PollIntervalMs) * time.Millisecond
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		started := time.Now()
		if samples, err := d.Read(ctx, d.tags); err == nil {
			for _, sample := range samples {
				d.publish(sample)
			}
			ms := time.Since(started).Milliseconds()
			d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: fmt.Sprintf("OK %dms (%d samples)", ms, len(samples)), CycleMs: &ms})
		} else if ctx.Err() == nil {
			d.mu.RLock()
			connected := d.client != nil && d.client.IsConnected()
			d.mu.RUnlock()
			state := "offline"
			if connected {
				state = "connecting"
			}
			d.setStatus(ChannelStatus{ID: d.channel.ID, State: state, Detail: err.Error()})
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *mqttDriver) onMessage(_ mqtt.Client, message mqtt.Message) {
	topic := message.Topic()
	payload := message.Payload()
	d.mu.RLock()
	matched := make([]Tag, 0, 2)
	for i := range d.tags {
		if d.tags[i].Address == topic {
			matched = append(matched, d.tags[i])
		}
	}
	d.mu.RUnlock()
	if len(matched) == 0 {
		return
	}
	now := time.Now().UnixMilli()
	// Evaluate ALL tags subscribed to a shared topic so multi-field JSON payloads update every tag.
	for _, tag := range matched {
		path := ""
		if dot := strings.LastIndex(tag.Name, "."); dot >= 0 {
			path = strings.ToLower(tag.Name[dot+1:])
		}
		value, ok := decodeMQTTValuePath(payload, tag.DataType, path)
		if ok {
			d.mu.Lock()
			d.latest[tag.ID] = mqttLatestEntry{value: value, receivedAt: now}
			d.mu.Unlock()
		}
	}
}

func decodeMQTTValue(payload []byte, dataType string) (Value, bool) {
	return decodeMQTTValuePath(payload, dataType, "")
}

func decodeMQTTValuePath(payload []byte, dataType, path string) (Value, bool) {
	var envelope struct {
		Value any `json:"value"`
	}
	var object map[string]any
	if json.Unmarshal(payload, &object) == nil {
		var selected any
		if path != "" {
			// Match exact key or case-insensitive key
			if v, exists := object[path]; exists {
				selected = v
			} else {
				for k, v := range object {
					if strings.EqualFold(k, path) {
						selected = v
						break
					}
				}
			}
		}
		if selected == nil {
			selected = object["value"]
		}
		if selected != nil {
			payloadValue, _ := json.Marshal(selected)
			payload = payloadValue
		}
	} else if json.Unmarshal(payload, &envelope) == nil && envelope.Value != nil {
		payloadValue, _ := json.Marshal(envelope.Value)
		payload = payloadValue
	}
	raw := strings.TrimSpace(string(payload))
	if strings.EqualFold(dataType, "Bool") {
		v, err := strconv.ParseBool(strings.Trim(raw, `"`))
		return BoolValue(v), err == nil
	}
	if strings.EqualFold(dataType, "String") {
		return StringValue(strings.Trim(raw, `"`)), true
	}
	v, err := strconv.ParseFloat(strings.Trim(raw, `"`), 64)
	return NumberValue(v), err == nil
}

func valueToJSON(value Value) []byte {
	if value.Number != nil {
		return []byte(strconv.FormatFloat(*value.Number, 'f', -1, 64))
	}
	if value.Bool != nil {
		return []byte(strconv.FormatBool(*value.Bool))
	}
	if value.String != nil {
		encoded, _ := json.Marshal(*value.String)
		return encoded
	}
	return []byte("null")
}
