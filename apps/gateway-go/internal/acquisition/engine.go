package acquisition

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Engine struct {
	// applyMu 串行化 Apply/Reload，避免两次配置变更交错启停同一通道。
	applyMu            sync.Mutex
	mu                 sync.RWMutex
	channels           []Channel
	tags               []Tag
	drivers            map[string]Driver
	statuses           map[string]ChannelStatus
	snapshots          map[string]Sample
	factory            DriverFactory
	onSample           func(Sample)
	onStatus           func(ChannelStatus)
	runCtx             context.Context
	samplesTotal       uint64
	statusUpdates      uint64
	offlineTransitions uint64
	recoveries         uint64
	latencyTotalMs     uint64
	latencySamples     uint64
	lastLatencyMs      int64
	previousStates     map[string]string
	stats              map[string]*channelStats
	tagChannel         map[string]string
	tagIndex           map[string]Tag
}

// RuntimeMetrics is the low-cardinality acquisition health snapshot exposed by
// the API. Per-tag values remain available through Snapshot and /api/tags/live.
type RuntimeMetrics struct {
	SamplesTotal       uint64 `json:"samplesTotal"`
	StatusUpdates      uint64 `json:"statusUpdates"`
	Channels           int    `json:"channels"`
	Online             int    `json:"online"`
	Offline            int    `json:"offline"`
	Connecting         int    `json:"connecting"`
	Disabled           int    `json:"disabled"`
	Error              int    `json:"error"`
	Unknown            int    `json:"unknown"`
	OfflineTransitions uint64 `json:"offlineTransitions"`
	Recoveries         uint64 `json:"recoveries"`
	LatencyTotalMs     uint64 `json:"latencyTotalMs"`
	LatencySamples     uint64 `json:"latencySamples"`
	LastLatencyMs      int64  `json:"lastLatencyMs"`
}

func NewEngine(channels []Channel, tags []Tag, factory DriverFactory) *Engine {
	return &Engine{
		channels:       append([]Channel(nil), channels...),
		tags:           append([]Tag(nil), tags...),
		drivers:        make(map[string]Driver),
		statuses:       make(map[string]ChannelStatus),
		snapshots:      make(map[string]Sample),
		previousStates: make(map[string]string),
		factory:        factory,
		tagChannel:     buildTagChannel(tags),
		tagIndex:       buildTagIndex(tags),
	}
}

// SetOnSample registers the runtime event sink used by the API layer.
func (e *Engine) SetOnSample(callback func(Sample)) {
	e.mu.Lock()
	e.onSample = callback
	e.mu.Unlock()
}

// SetOnStatus registers the runtime channel-status event sink.
func (e *Engine) SetOnStatus(callback func(ChannelStatus)) {
	e.mu.Lock()
	e.onStatus = callback
	e.mu.Unlock()
}

func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	e.runCtx = ctx
	channels := append([]Channel(nil), e.channels...)
	e.mu.Unlock()
	enabledCount := 0
	for _, ch := range channels {
		if ch.Enabled {
			enabledCount++
		}
	}
	slot := 0
	for _, channel := range channels {
		startCtx := ctx
		if channel.Enabled && enabledCount > 1 {
			intervalMs := channel.PollIntervalMs
			if intervalMs < 200 {
				intervalMs = 200
			}
			// 将各通道首次轮询相位均匀错开，避免同一毫秒并发冲击网络/PLC（FR-M3-01）
			offsetMs := (slot * intervalMs) / enabledCount
			if offsetMs > 0 {
				startCtx = WithStartOffset(ctx, time.Duration(offsetMs)*time.Millisecond)
			}
			slot++
		}
		e.startChannel(startCtx, channel, e.tagsForChannel(channel.ID))
	}
	return nil
}

// startChannel 为一个通道建驱动并启动，结果写入通道状态。
func (e *Engine) startChannel(ctx context.Context, channel Channel, channelTags []Tag) {
	if !channel.Enabled {
		e.setStatus(ChannelStatus{ID: channel.ID, State: "disabled"})
		return
	}
	if e.factory == nil {
		e.setStatus(ChannelStatus{ID: channel.ID, State: "disabled", Detail: "no driver factory configured"})
		return
	}
	driver := e.factory(channel, channelTags, e.publish, e.setStatus)
	if driver == nil {
		e.setStatus(ChannelStatus{ID: channel.ID, State: "error", Detail: "driver factory returned nil"})
		return
	}
	e.mu.Lock()
	e.drivers[channel.ID] = driver
	e.mu.Unlock()
	e.setStatus(ChannelStatus{ID: channel.ID, State: "connecting"})
	if err := driver.Start(ctx); err != nil {
		e.setStatus(ChannelStatus{ID: channel.ID, State: "error", Detail: err.Error()})
		return
	}
}

// Apply 切换到新的通道与位号配置，只重启有变化的通道（C5）。
//
// 通道参数或其下位号有任何变化即视为变化：驱动在创建时拿到位号列表，改位号也必须重建驱动。
// 未变化的通道保持连接与采集不中断。被删除的通道停止驱动，并清掉它的状态和位号快照。
// 返回被停止或重启的通道 ID（含新增、删除）。
func (e *Engine) Apply(ctx context.Context, channels []Channel, tags []Tag) ([]string, error) {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()

	e.mu.RLock()
	oldChannels := channelIndex(e.channels)
	oldTags := tagsByChannel(e.tags)
	runCtx := e.runCtx
	e.mu.RUnlock()
	if runCtx == nil {
		runCtx = context.Background()
	}
	newChannels := channelIndex(channels)
	newTags := tagsByChannel(tags)

	changed := map[string]bool{}
	for id, old := range oldChannels {
		next, ok := newChannels[id]
		if !ok || !reflect.DeepEqual(old, next) || !reflect.DeepEqual(oldTags[id], newTags[id]) {
			changed[id] = true
		}
	}
	for id := range newChannels {
		if _, ok := oldChannels[id]; !ok {
			changed[id] = true
		}
	}

	var firstErr error
	for id := range changed {
		e.mu.RLock()
		driver := e.drivers[id]
		e.mu.RUnlock()
		if driver != nil {
			if err := driver.Stop(ctx); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("stop channel %s: %w", id, err)
			}
		}
	}

	keep := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !changed[tag.ChannelID] {
			keep[tag.ID] = true
		}
	}
	e.mu.Lock()
	for id := range changed {
		delete(e.drivers, id)
		delete(e.statuses, id)
	}
	// 变化通道的位号重新采集；已删除位号的快照一并清掉。
	for tagID := range e.snapshots {
		if !keep[tagID] {
			delete(e.snapshots, tagID)
		}
	}
	e.channels = append([]Channel(nil), channels...)
	e.tags = append([]Tag(nil), tags...)
	e.tagChannel = buildTagChannel(tags)
	e.tagIndex = buildTagIndex(tags)
	e.mu.Unlock()

	restarted := make([]string, 0, len(changed))
	for _, channel := range channels {
		if changed[channel.ID] {
			e.startChannel(runCtx, channel, newTags[channel.ID])
		}
	}
	for id := range changed {
		restarted = append(restarted, id)
	}
	return restarted, firstErr
}

func channelIndex(channels []Channel) map[string]Channel {
	index := make(map[string]Channel, len(channels))
	for _, channel := range channels {
		index[channel.ID] = channel
	}
	return index
}

func tagsByChannel(tags []Tag) map[string][]Tag {
	out := map[string][]Tag{}
	for _, tag := range tags {
		out[tag.ChannelID] = append(out[tag.ChannelID], tag)
	}
	return out
}

// Reload replaces channels and tags while keeping the engine's parent context.
// It is used by configuration APIs so persisted edits take effect immediately.
func (e *Engine) Reload(ctx context.Context, channels []Channel, tags []Tag) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	if err := e.Stop(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	runCtx := e.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	e.channels = append([]Channel(nil), channels...)
	e.tags = append([]Tag(nil), tags...)
	e.tagChannel = buildTagChannel(tags)
	e.tagIndex = buildTagIndex(tags)
	e.drivers = make(map[string]Driver)
	e.statuses = make(map[string]ChannelStatus)
	e.snapshots = make(map[string]Sample)
	e.mu.Unlock()
	return e.Start(runCtx)
}

func (e *Engine) tagsForChannel(channelID string) []Tag {
	e.mu.RLock()
	defer e.mu.RUnlock()
	tags := make([]Tag, 0)
	for _, tag := range e.tags {
		if tag.ChannelID == channelID {
			tags = append(tags, tag)
		}
	}
	return tags
}

func (e *Engine) Stop(ctx context.Context) error {
	e.mu.RLock()
	drivers := make([]Driver, 0, len(e.drivers))
	for _, driver := range e.drivers {
		drivers = append(drivers, driver)
	}
	e.mu.RUnlock()

	var firstErr error
	for _, driver := range drivers {
		if err := driver.Stop(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (e *Engine) Snapshot() []Sample {
	e.mu.RLock()
	defer e.mu.RUnlock()
	result := make([]Sample, 0, len(e.snapshots))
	for _, sample := range e.snapshots {
		result = append(result, sample)
	}
	return result
}

func (e *Engine) SnapshotValue(tagID string) any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	sample, ok := e.snapshots[tagID]
	if !ok {
		return nil
	}
	if sample.Value.Number != nil {
		return *sample.Value.Number
	}
	if sample.Value.Bool != nil {
		return *sample.Value.Bool
	}
	if sample.Value.String != nil {
		return *sample.Value.String
	}
	return nil
}

func (e *Engine) SnapshotByID(tagID string) (Sample, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	sample, ok := e.snapshots[tagID]
	return sample, ok
}

func (e *Engine) Statuses() []ChannelStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	result := make([]ChannelStatus, 0, len(e.statuses))
	for _, status := range e.statuses {
		result = append(result, status)
	}
	return result
}

func (e *Engine) Metrics() RuntimeMetrics {
	e.mu.RLock()
	defer e.mu.RUnlock()
	metrics := RuntimeMetrics{
		SamplesTotal:       e.samplesTotal,
		StatusUpdates:      e.statusUpdates,
		Channels:           len(e.channels),
		OfflineTransitions: e.offlineTransitions,
		Recoveries:         e.recoveries,
		LatencyTotalMs:     e.latencyTotalMs,
		LatencySamples:     e.latencySamples,
		LastLatencyMs:      e.lastLatencyMs,
	}
	for _, status := range e.statuses {
		switch status.State {
		case "online":
			metrics.Online++
		case "offline":
			metrics.Offline++
		case "connecting":
			metrics.Connecting++
		case "disabled":
			metrics.Disabled++
		case "error":
			metrics.Error++
		default:
			metrics.Unknown++
		}
	}
	return metrics
}

// TestChannel runs a real protocol handshake/probe via Driver.Test for the given
// channel ID, returning the measured round-trip latency and any error.
func (e *Engine) TestChannel(ctx context.Context, channelID string) (time.Duration, ChannelStatus, error) {
	e.mu.RLock()
	var ch Channel
	var found bool
	for _, c := range e.channels {
		if c.ID == channelID {
			ch, found = c, true
			break
		}
	}
	driver := e.drivers[channelID]
	status := e.statuses[channelID]
	factory := e.factory
	e.mu.RUnlock()
	if !found {
		return 0, ChannelStatus{}, fmt.Errorf("channel not found: %s", channelID)
	}
	channelTags := e.tagsForChannel(channelID)
	tempDriver := false
	if driver == nil {
		if factory == nil {
			return 0, status, fmt.Errorf("driver factory unavailable")
		}
		driver = factory(ch, channelTags, func(Sample) {}, func(ChannelStatus) {})
		if driver == nil {
			return 0, status, fmt.Errorf("no driver available for protocol %s", ch.Protocol)
		}
		tempDriver = true
		defer driver.Stop(context.Background())
	}
	started := time.Now()
	err := driver.Test(ctx, channelTags)
	rtt := time.Since(started)
	if !tempDriver {
		e.mu.RLock()
		status = e.statuses[channelID]
		e.mu.RUnlock()
	}
	return rtt, status, err
}

func (e *Engine) Write(ctx context.Context, tagID string, value Value) error {
	e.mu.RLock()
	tag, found := e.tagIndex[tagID]
	driver := e.drivers[tag.ChannelID]
	e.mu.RUnlock()
	if !found {
		return fmt.Errorf("unknown tag: %s", tagID)
	}
	if driver == nil {
		return fmt.Errorf("channel driver unavailable: %s", tag.ChannelID)
	}
	rawValue, err := invertScaleAndCheckLimits(tag, value)
	if err != nil {
		return err
	}
	if err := driver.Write(ctx, tag, rawValue); err != nil {
		return err
	}
	e.publishNormalized(Sample{TagID: tag.ID, Value: value, Quality: QualityGood, SampledAt: time.Now().UnixMilli(), ReceivedAt: time.Now().UnixMilli()})
	return nil
}

func (e *Engine) publish(sample Sample) {
	e.mu.RLock()
	tag, hasTag := e.tagIndex[sample.TagID]
	e.mu.RUnlock()
	if hasTag && sample.Quality != QualityBad {
		sample.Value = applyScale(tag, sample.Value)
	}
	e.publishNormalized(sample)
}

func (e *Engine) publishNormalized(sample Sample) {
	if sample.ReceivedAt == 0 {
		sample.ReceivedAt = time.Now().UnixMilli()
	}
	e.mu.Lock()
	e.samplesTotal++
	e.snapshots[sample.TagID] = sample
	e.recordSampleLocked(sample.TagID, sample.ReceivedAt)
	callback := e.onSample
	e.mu.Unlock()
	if callback != nil {
		callback(sample)
	}
}

func applyScale(tag Tag, v Value) Value {
	if v.Number == nil {
		return v
	}
	if tag.Scale == 0 && tag.Offset == 0 {
		return v
	}
	scale := tag.Scale
	if scale == 0 {
		scale = 1
	}
	return NumberValue((*v.Number)*scale + tag.Offset)
}

func invertScaleAndCheckLimits(tag Tag, eng Value) (Value, error) {
	if eng.Number == nil {
		return eng, nil
	}
	val := *eng.Number
	if tag.EngMin != nil && val < *tag.EngMin {
		return Value{}, fmt.Errorf("value %g is below engineering minimum %g", val, *tag.EngMin)
	}
	if tag.EngMax != nil && val > *tag.EngMax {
		return Value{}, fmt.Errorf("value %g exceeds engineering maximum %g", val, *tag.EngMax)
	}
	if tag.Scale == 0 && tag.Offset == 0 {
		return eng, nil
	}
	scale := tag.Scale
	if scale == 0 {
		scale = 1
	}
	return NumberValue((val - tag.Offset) / scale), nil
}

func buildTagIndex(tags []Tag) map[string]Tag {
	m := make(map[string]Tag, len(tags))
	for _, t := range tags {
		m[t.ID] = t
	}
	return m
}

func (e *Engine) setStatus(status ChannelStatus) {
	e.mu.Lock()
	e.statusUpdates++
	previous := e.previousStates[status.ID]
	if status.State == "offline" && previous != "offline" {
		e.offlineTransitions++
	}
	if status.State == "online" && previous == "offline" {
		e.recoveries++
	}
	var latency int64
	var hasLatency bool
	if status.CycleMs != nil && *status.CycleMs >= 0 {
		latency, hasLatency = *status.CycleMs, true
	} else {
		latency, hasLatency = statusLatency(status.Detail)
	}
	if hasLatency {
		e.latencyTotalMs += uint64(latency)
		e.latencySamples++
		e.lastLatencyMs = latency
	}
	e.recordStatusLocked(status, previous, latency, hasLatency)
	e.previousStates[status.ID] = status.State
	e.statuses[status.ID] = status
	callback := e.onStatus
	e.mu.Unlock()
	if callback != nil {
		callback(status)
	}
}

func statusLatency(detail string) (int64, bool) {
	if !strings.Contains(detail, "OK ") {
		return 0, false
	}
	for _, field := range strings.Fields(detail) {
		field = strings.TrimRight(field, ",;")
		if !strings.HasSuffix(field, "ms") {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSuffix(field, "ms"), 10, 64)
		if err == nil && value >= 0 {
			return value, true
		}
	}
	return 0, false
}
