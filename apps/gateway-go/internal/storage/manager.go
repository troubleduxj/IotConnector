package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
)

const (
	// LocalSQLiteSinkID 是网关内置 SQLite 历史与本地快照归档源的固定 ID。
	LocalSQLiteSinkID = "local-sqlite"
	// EnvTDengineSinkID 是由启动环境变量 TDENGINE_URL 自动引导时的默认 ID，
	// 与 SQLite v5 迁移的 sink_id 默认值 'default' 保持一致，升级无损继承积压队列。
	EnvTDengineSinkID = "default"
)

// ManagerOptions 配置多时序库管理器。
type ManagerOptions struct {
	Deps                 RuntimeDeps
	Initial              []SinkConfig
	EnvBootstrap         *SinkConfig
	LegacyQueueFile      string
	LegacyAlarmQueueFile string
	DefaultMaxQueue      int
}

// Manager 统一编排多时序库连接池、隔离 Outbox 队列、热重载与历史主源选择。
type Manager struct {
	mu                   sync.RWMutex
	deps                 RuntimeDeps
	envBootstrap         *SinkConfig
	legacyQueueFile      string
	legacyAlarmQueueFile string
	defaultMaxQueue      int
	pointSeq             atomic.Int64
	alarmSeq             atomic.Int64
	sinks                map[string]*sinkRunner
	order                []string
}

type sinkRunner struct {
	mu                 sync.Mutex
	mgr                *Manager
	cfg                SinkConfig
	fingerprint        string
	backend            Backend
	caps               Capabilities
	openErr            string
	queue              []Point
	alarmQueue         []queuedAlarm
	state              string
	written            int
	dropped            int
	lastErr            string
	lastFlushAt        int64
	lastFlushLatencyMs int64
	writeTimes         []int64
}

// NewManager 构造多时序库管理器并加载初始数据源与隔离 Outbox 队列。
func NewManager(opts ManagerOptions) *Manager {
	if opts.DefaultMaxQueue <= 0 {
		opts.DefaultMaxQueue = 100000
	}
	m := &Manager{
		deps:                 opts.Deps,
		envBootstrap:         opts.EnvBootstrap,
		legacyQueueFile:      opts.LegacyQueueFile,
		legacyAlarmQueueFile: opts.LegacyAlarmQueueFile,
		defaultMaxQueue:      opts.DefaultMaxQueue,
		sinks:                make(map[string]*sinkRunner),
	}
	if opts.Deps.StateDB != nil {
		ctx := context.Background()
		if n, err := opts.Deps.StateDB.NextID(ctx, "outbox_points"); err == nil {
			m.pointSeq.Store(n)
		}
		if n, err := opts.Deps.StateDB.NextID(ctx, "outbox_alarms"); err == nil {
			m.alarmSeq.Store(n)
		}
	}
	_ = m.Reconfigure(context.Background(), opts.Initial)
	return m
}

// EnvSinkFromWriterConfig 从旧式 TDengine 启动配置推导引导 SinkConfig。
func EnvSinkFromWriterConfig(cfg Config) *SinkConfig {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil
	}
	id := cfg.SinkID
	if id == "" {
		id = EnvTDengineSinkID
	}
	dbName := cfg.Database
	if dbName == "" {
		dbName = "factory_bridge"
	}
	stName := cfg.SuperTable
	if stName == "" {
		stName = "st_factory_equipment"
	}
	user := cfg.User
	if user == "" {
		user = "root"
	}
	keepDays := cfg.KeepDays
	if keepDays <= 0 {
		keepDays = 365
	}
	return &SinkConfig{
		ID:       id,
		Name:     "TDengine (环境变量默认)",
		Driver:   "tdengine",
		Enabled:  true,
		Source:   "env",
		MaxQueue: cfg.MaxQueue,
		Params: map[string]any{
			"url":        cfg.URL,
			"user":       user,
			"password":   cfg.Password,
			"database":   dbName,
			"superTable": stName,
			"keepDays":   keepDays,
		},
		Routing: RoutingPolicy{
			Mode:            "all",
			WriteAlarms:     true,
			IsPrimaryReader: true,
		},
	}
}

// Reconfigure 按配置 Diff 热更新数据源池：仅重建参数变化的数据源，未变更的数据源不断流。
func (m *Manager) Reconfigure(_ context.Context, configured []SinkConfig) error {
	desired := m.buildDesiredList(configured)

	m.mu.Lock()
	defer m.mu.Unlock()

	seen := make(map[string]bool, len(desired))
	nextOrder := make([]string, 0, len(desired))
	for _, cfg := range desired {
		seen[cfg.ID] = true
		nextOrder = append(nextOrder, cfg.ID)
		fp := sinkFingerprint(cfg)
		if existing, ok := m.sinks[cfg.ID]; ok && existing.fingerprint == fp {
			existing.mu.Lock()
			existing.cfg.Name = cfg.Name
			existing.cfg.Routing = cfg.Routing
			existing.cfg.Source = cfg.Source
			existing.cfg.ReadOnly = cfg.ReadOnly
			if cfg.MaxQueue > 0 {
				existing.cfg.MaxQueue = cfg.MaxQueue
			}
			existing.mu.Unlock()
			continue
		}
		if old, ok := m.sinks[cfg.ID]; ok && old.backend != nil {
			_ = old.backend.Close()
		}
		m.sinks[cfg.ID] = m.newRunner(cfg, fp)
	}
	for id, old := range m.sinks {
		if !seen[id] {
			if old.backend != nil {
				_ = old.backend.Close()
			}
			delete(m.sinks, id)
		}
	}
	m.order = nextOrder
	return nil
}

func (m *Manager) buildDesiredList(configured []SinkConfig) []SinkConfig {
	list := make([]SinkConfig, 0, len(configured)+2)
	hasExternal := false
	hasLocal := false
	hasPrimary := false

	for _, raw := range configured {
		cfg := cloneSinkConfig(raw)
		if cfg.ID == "" || cfg.Driver == "" {
			continue
		}
		if cfg.MaxQueue <= 0 {
			cfg.MaxQueue = m.defaultMaxQueue
		}
		if cfg.Routing.Mode == "" {
			cfg.Routing.Mode = "all"
		}
		if cfg.ID == LocalSQLiteSinkID || cfg.Driver == "sqlite" {
			hasLocal = true
			cfg.ID = LocalSQLiteSinkID
			cfg.Driver = "sqlite"
			cfg.Source = "builtin"
			cfg.ReadOnly = true
			cfg.Enabled = true
			if cfg.Name == "" {
				cfg.Name = "内置 SQLite 历史库"
			}
		} else {
			hasExternal = true
			if cfg.Source == "" {
				cfg.Source = "config"
			}
		}
		if cfg.Enabled && cfg.Routing.IsPrimaryReader {
			if hasPrimary {
				cfg.Routing.IsPrimaryReader = false
			} else {
				hasPrimary = true
			}
		}
		list = append(list, cfg)
	}

	if !hasExternal && m.envBootstrap != nil {
		envCfg := cloneSinkConfig(*m.envBootstrap)
		if envCfg.MaxQueue <= 0 {
			envCfg.MaxQueue = m.defaultMaxQueue
		}
		if hasPrimary {
			envCfg.Routing.IsPrimaryReader = false
		} else if envCfg.Enabled && envCfg.Routing.IsPrimaryReader {
			hasPrimary = true
		}
		list = append([]SinkConfig{envCfg}, list...)
	}

	if !hasLocal && m.deps.StateDB != nil {
		list = append(list, SinkConfig{
			ID:       LocalSQLiteSinkID,
			Name:     "内置 SQLite 历史库",
			Driver:   "sqlite",
			Enabled:  true,
			Source:   "builtin",
			ReadOnly: true,
			MaxQueue: 0,
			Params:   map[string]any{},
			Routing: RoutingPolicy{
				Mode:            "rules_only",
				WriteAlarms:     false,
				IsPrimaryReader: !hasPrimary,
			},
		})
	}
	return list
}

func (m *Manager) newRunner(cfg SinkConfig, fp string) *sinkRunner {
	r := &sinkRunner{
		mgr:         m,
		cfg:         cfg,
		fingerprint: fp,
		state:       "disabled",
	}
	driver, ok := GetDriver(cfg.Driver)
	if !ok {
		r.openErr = fmt.Sprintf("unknown storage driver %q", cfg.Driver)
		r.state = "offline"
		r.lastErr = r.openErr
		return r
	}
	r.caps = driver.Descriptor().Capabilities
	if !cfg.Enabled {
		r.state = "disabled"
		if cfg.Driver != "sqlite" {
			r.loadOutbox()
		}
		return r
	}
	backend, err := driver.Open(cfg, m.deps)
	if err != nil {
		r.openErr = err.Error()
		r.state = "offline"
		r.lastErr = err.Error()
		if cfg.Driver != "sqlite" {
			r.loadOutbox()
		}
		return r
	}
	r.backend = backend
	if cfg.Driver == "sqlite" {
		if m.deps.StateDB != nil {
			r.state = "online"
		} else {
			r.state = "offline"
		}
		return r
	}
	r.state = "offline"
	r.loadOutbox()
	return r
}

func (r *sinkRunner) loadOutbox() {
	if r.mgr.deps.StateDB == nil {
		return
	}
	ctx := context.Background()
	rows, err := r.mgr.deps.StateDB.QueryContext(ctx,
		`SELECT id, tag_id, tag_name, channel, data_type, value, quality, str_val, ts FROM outbox_points WHERE sink_id = ? ORDER BY id`,
		r.cfg.ID)
	if err == nil {
		for rows.Next() {
			var p Point
			if rows.Scan(&p.ID, &p.TagID, &p.TagName, &p.Channel, &p.DataType, &p.Value, &p.Quality, &p.StrVal, &p.Timestamp) == nil {
				r.queue = append(r.queue, p)
			}
		}
		rows.Close()
	}
	alarmRows, err := r.mgr.deps.StateDB.QueryContext(ctx,
		`SELECT id, payload FROM outbox_alarms WHERE sink_id = ? ORDER BY id`,
		r.cfg.ID)
	if err == nil {
		for alarmRows.Next() {
			var item queuedAlarm
			var payload string
			if alarmRows.Scan(&item.id, &payload) == nil && json.Unmarshal([]byte(payload), &item.event) == nil {
				r.alarmQueue = append(r.alarmQueue, item)
			}
		}
		alarmRows.Close()
	}
	if r.cfg.ID == EnvTDengineSinkID {
		if len(r.queue) == 0 && r.mgr.legacyQueueFile != "" {
			r.importLegacyPoints(ctx, r.mgr.legacyQueueFile)
		}
		if len(r.alarmQueue) == 0 && r.mgr.legacyAlarmQueueFile != "" {
			r.importLegacyAlarms(ctx, r.mgr.legacyAlarmQueueFile)
		}
	}
}

func (r *sinkRunner) importLegacyPoints(ctx context.Context, queueFile string) {
	files, _ := filepath.Glob(queueFile + ".part-*")
	sort.Strings(files)
	if _, err := os.Stat(queueFile); err == nil {
		files = append([]string{queueFile}, files...)
	}
	if len(files) == 0 {
		return
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var values []Point
		if json.Unmarshal(b, &values) != nil {
			continue
		}
		for _, p := range values {
			p.ID = r.mgr.pointSeq.Add(1)
			r.queue = append(r.queue, p)
			if r.mgr.deps.State != nil {
				r.mgr.deps.State.Exec(
					`INSERT INTO outbox_points(id, sink_id, tag_id, tag_name, channel, data_type, value, quality, str_val, ts) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					p.ID, r.cfg.ID, p.TagID, p.TagName, p.Channel, p.DataType, p.Value, p.Quality, p.StrVal, p.Timestamp)
			}
		}
	}
	if over := len(r.queue) - r.cfg.MaxQueue; over > 0 {
		r.queue = r.queue[over:]
		if r.mgr.deps.State != nil {
			r.mgr.deps.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ? AND id < ?`, r.cfg.ID, r.queue[0].ID)
		}
	}
	if r.mgr.deps.State != nil && r.mgr.deps.State.Flush(ctx) != nil {
		return
	}
	for _, file := range files {
		_ = os.Rename(file, file+".migrated")
	}
}

func (r *sinkRunner) importLegacyAlarms(ctx context.Context, alarmFile string) {
	b, err := os.ReadFile(alarmFile)
	if err != nil {
		return
	}
	var events []AlarmEvent
	if json.Unmarshal(b, &events) != nil {
		return
	}
	for _, ev := range events {
		payload, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		id := r.mgr.alarmSeq.Add(1)
		r.alarmQueue = append(r.alarmQueue, queuedAlarm{id: id, event: ev})
		if r.mgr.deps.State != nil {
			r.mgr.deps.State.Exec(`INSERT INTO outbox_alarms(id, sink_id, payload) VALUES (?, ?, ?)`, id, r.cfg.ID, string(payload))
		}
	}
	if r.mgr.deps.State != nil && r.mgr.deps.State.Flush(ctx) == nil {
		_ = os.Rename(alarmFile, alarmFile+".migrated")
	}
}

func (r *sinkRunner) matchesChannel(channelID string) bool {
	if !r.cfg.Enabled || r.cfg.Driver == "sqlite" {
		return false
	}
	switch r.cfg.Routing.Mode {
	case "all", "":
		return true
	case "channels":
		for _, id := range r.cfg.Routing.ChannelIDs {
			if id == channelID {
				return true
			}
		}
		return false
	default:
		// rules_only or disabled
		return false
	}
}

// EnqueuePoint 将采集样本扇出至所有匹配路由策略的数据源队列。
func (m *Manager) EnqueuePoint(tag acquisition.Tag, sample acquisition.Sample) {
	if sample.Value.Number == nil && sample.Value.Bool == nil && sample.Value.String == nil {
		return
	}
	val := 0.0
	strVal := ""
	if sample.Value.Number != nil {
		val = *sample.Value.Number
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return
		}
	} else if sample.Value.Bool != nil {
		if *sample.Value.Bool {
			val = 1
		}
	} else if sample.Value.String != nil {
		strVal = *sample.Value.String
	}
	q := qualityCode(sample.Quality)

	m.mu.RLock()
	runners := make([]*sinkRunner, 0, len(m.order))
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil {
			runners = append(runners, r)
		}
	}
	m.mu.RUnlock()

	for _, r := range runners {
		if !r.matchesChannel(tag.ChannelID) {
			continue
		}
		r.enqueuePoint(Point{
			TagID:     tag.ID,
			TagName:   tag.Name,
			Channel:   tag.ChannelID,
			DataType:  tag.DataType,
			Value:     val,
			Quality:   q,
			StrVal:    strVal,
			Timestamp: sample.SampledAt,
		})
	}
}

func (r *sinkRunner) enqueuePoint(p Point) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.cfg.Enabled {
		return
	}
	maxQ := r.cfg.MaxQueue
	if maxQ <= 0 {
		maxQ = 100000
	}
	if len(r.queue) >= maxQ {
		if r.mgr.deps.State != nil {
			r.mgr.deps.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ? AND id = ?`, r.cfg.ID, r.queue[0].ID)
		}
		r.queue = r.queue[1:]
		r.dropped++
		r.lastErr = "outbox overflow"
	}
	p.ID = r.mgr.pointSeq.Add(1)
	r.queue = append(r.queue, p)
	if r.mgr.deps.State != nil {
		r.mgr.deps.State.Exec(
			`INSERT INTO outbox_points(id, sink_id, tag_id, tag_name, channel, data_type, value, quality, str_val, ts) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, r.cfg.ID, p.TagID, p.TagName, p.Channel, p.DataType, p.Value, p.Quality, p.StrVal, p.Timestamp)
	}
}

// EnqueueAlarm 将告警事件扇出至开启 WriteAlarms 且支持告警落库的数据源。
func (m *Manager) EnqueueAlarm(event AlarmEvent) {
	m.mu.RLock()
	runners := make([]*sinkRunner, 0, len(m.order))
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil {
			runners = append(runners, r)
		}
	}
	m.mu.RUnlock()

	for _, r := range runners {
		r.mu.Lock()
		eligible := r.cfg.Enabled && r.cfg.Routing.WriteAlarms && r.caps.Alarms && r.cfg.Driver != "sqlite"
		if eligible {
			maxQ := r.cfg.MaxQueue
			if maxQ <= 0 {
				maxQ = 100000
			}
			if len(r.alarmQueue) >= maxQ {
				if r.mgr.deps.State != nil {
					r.mgr.deps.State.Exec(`DELETE FROM outbox_alarms WHERE sink_id = ? AND id = ?`, r.cfg.ID, r.alarmQueue[0].id)
				}
				r.alarmQueue = r.alarmQueue[1:]
				r.dropped++
			}
			id := r.mgr.alarmSeq.Add(1)
			r.alarmQueue = append(r.alarmQueue, queuedAlarm{id: id, event: event})
			if payload, err := json.Marshal(event); err == nil && r.mgr.deps.State != nil {
				r.mgr.deps.State.Exec(`INSERT INTO outbox_alarms(id, sink_id, payload) VALUES (?, ?, ?)`, id, r.cfg.ID, string(payload))
			}
		}
		r.mu.Unlock()
	}
}

// FlushAll 并行冲刷所有已启用外部数据源的 Outbox，单路异常互不阻塞。
func (m *Manager) FlushAll(ctx context.Context) {
	m.mu.RLock()
	runners := make([]*sinkRunner, 0, len(m.order))
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Enabled && r.cfg.Driver != "sqlite" {
			runners = append(runners, r)
		}
	}
	m.mu.RUnlock()

	var wg sync.WaitGroup
	for _, r := range runners {
		wg.Add(1)
		go func(runner *sinkRunner) {
			defer wg.Done()
			_ = runner.flush(ctx)
		}(r)
	}
	wg.Wait()
}

// FlushSink 手动立即补传指定数据源。
func (m *Manager) FlushSink(ctx context.Context, sinkID string) error {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return fmt.Errorf("database sink %q not found", sinkID)
	}
	return r.flush(ctx)
}

func (r *sinkRunner) flush(ctx context.Context) error {
	r.mu.Lock()
	if !r.cfg.Enabled {
		r.mu.Unlock()
		return nil
	}
	if r.cfg.Driver == "sqlite" {
		r.mu.Unlock()
		return nil
	}
	backend := r.backend
	if backend == nil {
		errMsg := r.openErr
		if errMsg == "" {
			errMsg = "backend not initialized"
		}
		r.state = "offline"
		r.lastErr = errMsg
		r.mu.Unlock()
		return errors.New(errMsg)
	}
	batchSize := len(r.queue)
	if batchSize > maxInsertPoints {
		batchSize = maxInsertPoints
	}
	batch := append([]Point(nil), r.queue[:batchSize]...)
	alarmBatch := append([]queuedAlarm(nil), r.alarmQueue...)
	r.mu.Unlock()

	if len(batch) == 0 && len(alarmBatch) == 0 {
		return nil
	}

	started := time.Now()
	if len(alarmBatch) > 0 {
		events := make([]AlarmEvent, 0, len(alarmBatch))
		for _, item := range alarmBatch {
			events = append(events, item.event)
		}
		if err := backend.WriteAlarms(ctx, events); err != nil {
			r.setFlushError(err)
			return err
		}
	}
	if len(batch) > 0 {
		if err := backend.WritePoints(ctx, batch); err != nil {
			r.setFlushError(err)
			return err
		}
	}
	latency := time.Since(started).Milliseconds()
	nowMs := time.Now().UnixMilli()

	r.mu.Lock()
	if len(alarmBatch) > 0 {
		last := alarmBatch[len(alarmBatch)-1].id
		for len(r.alarmQueue) > 0 && r.alarmQueue[0].id <= last {
			r.alarmQueue = r.alarmQueue[1:]
		}
		if r.mgr.deps.State != nil {
			r.mgr.deps.State.Exec(`DELETE FROM outbox_alarms WHERE sink_id = ? AND id <= ?`, r.cfg.ID, last)
		}
	}
	if len(batch) > 0 {
		last := batch[len(batch)-1].ID
		for len(r.queue) > 0 && r.queue[0].ID <= last {
			r.queue = r.queue[1:]
		}
		if r.mgr.deps.State != nil {
			r.mgr.deps.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ? AND id <= ?`, r.cfg.ID, last)
		}
	}
	r.state = "online"
	r.lastErr = ""
	r.written += len(batch)
	r.lastFlushAt = nowMs
	r.lastFlushLatencyMs = latency
	r.recordWriteRateLocked(nowMs, len(batch))
	r.mu.Unlock()
	return nil
}

func (r *sinkRunner) setFlushError(err error) {
	r.mu.Lock()
	r.state = "offline"
	r.lastErr = err.Error()
	r.mu.Unlock()
}

func (r *sinkRunner) recordWriteRateLocked(nowMs int64, count int) {
	cutoff := nowMs - 60_000
	for i := 0; i < count && len(r.writeTimes) < 50000; i++ {
		r.writeTimes = append(r.writeTimes, nowMs)
	}
	start := 0
	for start < len(r.writeTimes) && r.writeTimes[start] < cutoff {
		start++
	}
	r.writeTimes = r.writeTimes[start:]
}

func (r *sinkRunner) ratePerMinLocked(nowMs int64) int {
	cutoff := nowMs - 60_000
	start := 0
	for start < len(r.writeTimes) && r.writeTimes[start] < cutoff {
		start++
	}
	r.writeTimes = r.writeTimes[start:]
	return len(r.writeTimes)
}

// WriteSnapshot 将存储规则快照写入目标数据源列表（支持多库双写；缺省写默认可写数据源）。
func (m *Manager) WriteSnapshot(ctx context.Context, targetSinkIDs []string, rec SnapshotRecord) error {
	targets := m.resolveSnapshotRunners(targetSinkIDs)
	if len(targets) == 0 {
		return fmt.Errorf("no enabled storage sink supports snapshot writes")
	}
	var errs []string
	for _, r := range targets {
		r.mu.Lock()
		backend := r.backend
		r.mu.Unlock()
		if backend == nil {
			errs = append(errs, fmt.Sprintf("%s: backend unavailable", r.cfg.ID))
			continue
		}
		if err := backend.WriteSnapshot(ctx, rec); err != nil {
			r.setFlushError(err)
			errs = append(errs, fmt.Sprintf("%s: %v", r.cfg.ID, err))
			continue
		}
		nowMs := time.Now().UnixMilli()
		r.mu.Lock()
		r.state = "online"
		r.lastErr = ""
		r.written++
		r.lastFlushAt = nowMs
		r.recordWriteRateLocked(nowMs, 1)
		r.mu.Unlock()
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (m *Manager) resolveSnapshotRunners(targetSinkIDs []string) []*sinkRunner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(targetSinkIDs) > 0 {
		out := make([]*sinkRunner, 0, len(targetSinkIDs))
		for _, id := range targetSinkIDs {
			if r := m.sinks[strings.TrimSpace(id)]; r != nil && r.cfg.Enabled && r.caps.Snapshots {
				out = append(out, r)
			}
		}
		return out
	}
	// 默认优先级：主外部数据源 > 首个可用外部快照源 > 本地 SQLite
	var externalPrimary, firstExternal, localFallback *sinkRunner
	for _, id := range m.order {
		r := m.sinks[id]
		if r == nil || !r.cfg.Enabled || !r.caps.Snapshots {
			continue
		}
		if r.cfg.Driver == "sqlite" {
			localFallback = r
			continue
		}
		if r.cfg.Routing.IsPrimaryReader && externalPrimary == nil {
			externalPrimary = r
		}
		if firstExternal == nil {
			firstExternal = r
		}
	}
	if externalPrimary != nil {
		return []*sinkRunner{externalPrimary}
	}
	if firstExternal != nil {
		return []*sinkRunner{firstExternal}
	}
	if localFallback != nil {
		return []*sinkRunner{localFallback}
	}
	return nil
}

// QueryHistory 查询历史时序数据；sinkID 为空时自动选择主查询库，若未配置外库返回 nil 让上层回退内存/SQLite。
func (m *Manager) QueryHistory(ctx context.Context, sinkID string, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, string, error) {
	if sinkID != "" {
		r, ok := m.getRunner(sinkID)
		if !ok {
			return nil, sinkID, fmt.Errorf("database sink %q not found", sinkID)
		}
		r.mu.Lock()
		backend := r.backend
		enabled := r.cfg.Enabled
		r.mu.Unlock()
		if !enabled || backend == nil {
			return nil, sinkID, fmt.Errorf("database sink %q is disabled or offline", sinkID)
		}
		reader, ok := backend.(HistoryReader)
		if !ok {
			return nil, sinkID, fmt.Errorf("database sink %q does not support history reads", sinkID)
		}
		pts, err := reader.QueryHistory(ctx, tags, startMs, endMs, intervalSec)
		return pts, sinkID, err
	}

	// 自动选择主查询库
	m.mu.RLock()
	var primary *sinkRunner
	for _, id := range m.order {
		r := m.sinks[id]
		if r == nil || !r.cfg.Enabled || r.backend == nil || !r.caps.Read {
			continue
		}
		if r.cfg.Routing.IsPrimaryReader {
			primary = r
			break
		}
	}
	if primary == nil {
		for _, id := range m.order {
			r := m.sinks[id]
			if r != nil && r.cfg.Enabled && r.backend != nil && r.caps.Read && r.cfg.Driver != "sqlite" {
				primary = r
				break
			}
		}
	}
	m.mu.RUnlock()

	if primary == nil || primary.cfg.Driver == "sqlite" {
		return nil, LocalSQLiteSinkID, nil
	}
	reader, ok := primary.backend.(HistoryReader)
	if !ok {
		return nil, LocalSQLiteSinkID, nil
	}
	pts, err := reader.QueryHistory(ctx, tags, startMs, endMs, intervalSec)
	return pts, primary.cfg.ID, err
}

// TestSink 对已配置数据源执行分步连通性诊断。
func (m *Manager) TestSink(ctx context.Context, sinkID string) (TestReport, error) {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return TestReport{}, fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	backend := r.backend
	cfg := cloneSinkConfig(r.cfg)
	r.mu.Unlock()
	if backend == nil {
		// 即使当前停用，也允许临时打开测试连通性
		return m.TestAdHoc(ctx, cfg)
	}
	report := backend.TestConnection(ctx)
	r.mu.Lock()
	if r.cfg.Enabled {
		if report.OK {
			r.state = "online"
			r.lastErr = ""
		} else {
			r.state = "offline"
			r.lastErr = report.Error
		}
	}
	r.mu.Unlock()
	return report, nil
}

// TestAdHoc 在保存前预测试数据源配置。
func (m *Manager) TestAdHoc(ctx context.Context, cfg SinkConfig) (TestReport, error) {
	driver, ok := GetDriver(cfg.Driver)
	if !ok {
		return TestReport{OK: false, Error: fmt.Sprintf("unsupported driver %q", cfg.Driver)}, fmt.Errorf("unsupported driver %q", cfg.Driver)
	}
	if err := driver.Validate(cfg.Params); err != nil {
		return TestReport{
			OK:    false,
			Error: err.Error(),
			Steps: []TestStep{{Name: "validate", Label: "参数校验", OK: false, Detail: err.Error()}},
		}, nil
	}
	backend, err := driver.Open(cfg, m.deps)
	if err != nil {
		return TestReport{
			OK:    false,
			Error: err.Error(),
			Steps: []TestStep{{Name: "open", Label: "初始化连接", OK: false, Detail: err.Error()}},
		}, nil
	}
	defer backend.Close()
	return backend.TestConnection(ctx), nil
}

// InitSink 初始化指定数据源的库/表结构。
func (m *Manager) InitSink(ctx context.Context, sinkID string) error {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	backend := r.backend
	cfg := cloneSinkConfig(r.cfg)
	r.mu.Unlock()
	if backend == nil {
		driver, ok := GetDriver(cfg.Driver)
		if !ok {
			return fmt.Errorf("unsupported driver %q", cfg.Driver)
		}
		opened, err := driver.Open(cfg, m.deps)
		if err != nil {
			return err
		}
		defer opened.Close()
		return opened.InitSchema(ctx)
	}
	if err := backend.InitSchema(ctx); err != nil {
		r.setFlushError(err)
		return err
	}
	r.mu.Lock()
	if r.cfg.Enabled {
		r.state = "online"
		r.lastErr = ""
	}
	r.mu.Unlock()
	return nil
}

// InspectSchema 获取指定数据源的库表结构与容量概览。
func (m *Manager) InspectSchema(ctx context.Context, sinkID string) (SchemaOverview, error) {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return SchemaOverview{}, fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	backend := r.backend
	r.mu.Unlock()
	if backend == nil {
		return SchemaOverview{}, fmt.Errorf("database sink %q is disabled or offline", sinkID)
	}
	inspector, ok := backend.(SchemaInspector)
	if !ok {
		return SchemaOverview{}, fmt.Errorf("database sink %q does not support schema inspection", sinkID)
	}
	return inspector.InspectSchema(ctx)
}

// ApplyRetention 下发指定数据源的数据留存策略。
func (m *Manager) ApplyRetention(ctx context.Context, sinkID string, policy RetentionConfig) error {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	backend := r.backend
	r.mu.Unlock()
	if backend == nil {
		return fmt.Errorf("database sink %q is disabled or offline", sinkID)
	}
	rm, ok := backend.(RetentionManager)
	if !ok {
		return fmt.Errorf("database sink %q does not support retention updates", sinkID)
	}
	return rm.ApplyRetention(ctx, policy)
}

// QueryReadOnly 在受控只读安全沙箱中执行查询（强制 10 秒超时、≤200 行上限与方言写语句拦截）。
func (m *Manager) QueryReadOnly(ctx context.Context, sinkID, query string, maxRows int) (*QueryResult, error) {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return nil, fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	backend := r.backend
	enabled := r.cfg.Enabled
	r.mu.Unlock()
	if !enabled || backend == nil {
		return nil, fmt.Errorf("database sink %q is disabled or offline", sinkID)
	}
	querier, ok := backend.(ReadOnlyQuerier)
	if !ok {
		return nil, fmt.Errorf("database sink %q does not support read-only query explorer", sinkID)
	}
	qCtx, cancel := context.WithTimeout(ctx, DefaultQueryTimeout)
	defer cancel()
	return querier.QueryReadOnly(qCtx, query, ClampQueryMaxRows(maxRows))
}

// PurgeExternalData 清空所有支持 Purge 的启用外部时序库（供恢复出厂设置使用）。
func (m *Manager) PurgeExternalData(ctx context.Context) error {
	m.mu.RLock()
	runners := make([]*sinkRunner, 0, len(m.order))
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Enabled && r.cfg.Driver != "sqlite" {
			runners = append(runners, r)
		}
	}
	m.mu.RUnlock()

	var errs []string
	for _, r := range runners {
		r.mu.Lock()
		backend := r.backend
		r.mu.Unlock()
		if purger, ok := backend.(Purger); ok {
			if err := purger.Purge(ctx); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", r.cfg.ID, err))
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// OutboxSnapshot 返回指定数据源的离线缓存状态与队首预览（最多 previewLimit 条）。
func (m *Manager) OutboxSnapshot(sinkID string, previewLimit int) (OutboxSnapshot, bool) {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return OutboxSnapshot{}, false
	}
	if previewLimit <= 0 || previewLimit > 100 {
		previewLimit = 50
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.queue)
	if n > previewLimit {
		n = previewLimit
	}
	preview := make([]OutboxPreviewItem, 0, n)
	for i := 0; i < n; i++ {
		p := r.queue[i]
		preview = append(preview, OutboxPreviewItem{
			ID:        p.ID,
			TagID:     p.TagID,
			TagName:   p.TagName,
			Channel:   p.Channel,
			DataType:  p.DataType,
			Value:     p.Value,
			Quality:   qualityName(p.Quality),
			StrVal:    p.StrVal,
			Timestamp: p.Timestamp,
		})
	}
	return OutboxSnapshot{
		SinkID:             r.cfg.ID,
		Queued:             len(r.queue),
		AlarmQueued:        len(r.alarmQueue),
		MaxQueue:           r.cfg.MaxQueue,
		Written:            r.written,
		Dropped:            r.dropped,
		LastFlushAt:        r.lastFlushAt,
		LastFlushLatencyMs: r.lastFlushLatencyMs,
		LastError:          r.lastErr,
		Preview:            preview,
	}, true
}

// PurgeSinkOutbox 清空指定数据源的离线积压队列（内存 + SQLite）。
func (m *Manager) PurgeSinkOutbox(ctx context.Context, sinkID string) (int, error) {
	r, ok := m.getRunner(sinkID)
	if !ok {
		return 0, fmt.Errorf("database sink %q not found", sinkID)
	}
	r.mu.Lock()
	purged := len(r.queue) + len(r.alarmQueue)
	r.queue = nil
	r.alarmQueue = nil
	if r.lastErr == "outbox overflow" {
		r.lastErr = ""
	}
	r.mu.Unlock()
	if m.deps.State != nil {
		m.deps.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ?`, sinkID)
		m.deps.State.Exec(`DELETE FROM outbox_alarms WHERE sink_id = ?`, sinkID)
		if err := m.deps.State.Flush(ctx); err != nil {
			return purged, err
		}
	} else if m.deps.StateDB != nil {
		_, _ = m.deps.StateDB.ExecContext(ctx, `DELETE FROM outbox_points WHERE sink_id = ?`, sinkID)
		_, _ = m.deps.StateDB.ExecContext(ctx, `DELETE FROM outbox_alarms WHERE sink_id = ?`, sinkID)
	}
	return purged, nil
}

// ListConfigs 返回管理器当前正在运行的数据源配置副本（含 env 引导和内置 SQLite）。
func (m *Manager) ListConfigs() []SinkConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]SinkConfig, 0, len(m.order))
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil {
			r.mu.Lock()
			out = append(out, cloneSinkConfig(r.cfg))
			r.mu.Unlock()
		}
	}
	return out
}

// ListStatuses 返回全部数据源的实时健康、速率与积压状态。
func (m *Manager) ListStatuses() []SinkStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	nowMs := time.Now().UnixMilli()
	out := make([]SinkStatus, 0, len(m.order))
	for _, id := range m.order {
		r := m.sinks[id]
		if r == nil {
			continue
		}
		r.mu.Lock()
		endpoint, dbName := "", ""
		if r.backend != nil {
			endpoint = r.backend.Endpoint()
			dbName = r.backend.DatabaseName()
		} else {
			endpoint = redactEndpoint(ParamRawString(r.cfg.Params, "url", ""))
			dbName = ParamRawString(r.cfg.Params, "database", ParamRawString(r.cfg.Params, "bucket", ""))
		}
		out = append(out, SinkStatus{
			ID:                 r.cfg.ID,
			Name:               r.cfg.Name,
			Driver:             r.cfg.Driver,
			Source:             r.cfg.Source,
			Enabled:            r.cfg.Enabled,
			ReadOnly:           r.cfg.ReadOnly,
			State:              r.state,
			Endpoint:           endpoint,
			Database:           dbName,
			IsPrimaryReader:    r.cfg.Routing.IsPrimaryReader,
			RoutingMode:        r.cfg.Routing.Mode,
			WriteAlarms:        r.cfg.Routing.WriteAlarms,
			Capabilities:       r.caps,
			Queued:             len(r.queue),
			AlarmQueued:        len(r.alarmQueue),
			MaxQueue:           r.cfg.MaxQueue,
			Written:            r.written,
			Dropped:            r.dropped,
			WriteRatePerMin:    r.ratePerMinLocked(nowMs),
			LastFlushAt:        r.lastFlushAt,
			LastFlushLatencyMs: r.lastFlushLatencyMs,
			Error:              r.lastErr,
		})
		r.mu.Unlock()
	}
	return out
}

// AggregateStatus 聚合所有外部数据源的状态，向后兼容旧 /api/health、/api/metrics 与 WS storage-status。
func (m *Manager) AggregateStatus() Status {
	statuses := m.ListStatuses()
	agg := Status{Engine: "tdengine", State: "disabled"}
	externalCount := 0
	onlineCount := 0
	offlineErr := ""
	for _, st := range statuses {
		if st.Driver == "sqlite" || !st.Enabled {
			continue
		}
		if externalCount == 0 {
			agg.Engine = st.Driver
		}
		externalCount++
		agg.Queued += st.Queued
		agg.Written += st.Written
		agg.Dropped += st.Dropped
		if st.State == "online" {
			onlineCount++
		} else if offlineErr == "" && st.Error != "" {
			offlineErr = st.Error
		}
	}
	switch {
	case externalCount == 0:
		agg.State = "disabled"
	case onlineCount == externalCount:
		agg.State = "online"
	case onlineCount > 0:
		agg.State = "degraded"
		agg.Error = offlineErr
	default:
		agg.State = "offline"
		agg.Error = offlineErr
	}
	return agg
}

// DefaultSinkID 返回第一个已启用的外部数据源 ID，便于旧接口 /api/system/db-test|db-init 兼容转发。
func (m *Manager) DefaultSinkID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Enabled && r.cfg.Driver != "sqlite" {
			return r.cfg.ID
		}
	}
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Driver != "sqlite" {
			return r.cfg.ID
		}
	}
	return ""
}

// DefaultConfigSummary 返回默认外部数据源的脱敏地址和库名，供旧 /api/system/info 兼容。
func (m *Manager) DefaultConfigSummary() (string, string) {
	id := m.DefaultSinkID()
	if id == "" {
		return "", ""
	}
	for _, st := range m.ListStatuses() {
		if st.ID == id {
			return st.Endpoint, st.Database
		}
	}
	return "", ""
}

// HasSnapshotSink 报告是否存在任意支持快照写入的已启用数据源。
func (m *Manager) HasSnapshotSink() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Enabled && r.caps.Snapshots {
			return true
		}
	}
	return false
}

// HasEnabledExternal 报告是否至少有一个外部时序库处于启用状态。
func (m *Manager) HasEnabledExternal() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, id := range m.order {
		if r := m.sinks[id]; r != nil && r.cfg.Enabled && r.cfg.Driver != "sqlite" {
			return true
		}
	}
	return false
}

// Close 释放所有数据源连接句柄。
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.sinks {
		if r.backend != nil {
			_ = r.backend.Close()
		}
	}
	return nil
}

func (m *Manager) getRunner(id string) (*sinkRunner, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.sinks[id]
	return r, ok
}

func sinkFingerprint(cfg SinkConfig) string {
	key := struct {
		Driver   string         `json:"driver"`
		Enabled  bool           `json:"enabled"`
		Params   map[string]any `json:"params"`
		MaxQueue int            `json:"maxQueue"`
	}{
		Driver:   cfg.Driver,
		Enabled:  cfg.Enabled,
		Params:   cfg.Params,
		MaxQueue: cfg.MaxQueue,
	}
	b, _ := json.Marshal(key)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func cloneSinkConfig(in SinkConfig) SinkConfig {
	out := in
	if in.Params != nil {
		out.Params = make(map[string]any, len(in.Params))
		for k, v := range in.Params {
			out.Params[k] = v
		}
	} else {
		out.Params = map[string]any{}
	}
	if in.Routing.ChannelIDs != nil {
		out.Routing.ChannelIDs = append([]string(nil), in.Routing.ChannelIDs...)
	}
	return out
}
