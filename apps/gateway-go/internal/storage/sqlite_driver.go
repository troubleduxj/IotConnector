package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

type sqliteDriver struct{}

func init() {
	Register(sqliteDriver{})
}

func (sqliteDriver) Kind() string { return "sqlite" }

func (sqliteDriver) Descriptor() DriverDescriptor {
	return DriverDescriptor{
		Kind:          "sqlite",
		DisplayName:   "SQLite (内置历史库)",
		Category:      "embedded",
		Description:   "网关内置嵌入式 SQLite 历史与快照归档库，零外部部署依赖，支持断网兜底查询与本地存储规则快照落库。",
		DescriptionEn: "Built-in embedded SQLite historian & snapshot archive with zero external dependencies.",
		TargetLabel:   "快照归档表名",
		TargetLabelEn: "Snapshot Archive Name",
		QueryLanguage: "SQLite SQL (RO)",
		QueryTemplates: []QueryTemplate{
			{Label: "最新 20 条点位历史", LabelEn: "Latest 20 history points", Query: "SELECT tag_id, ts, value FROM history_points ORDER BY ts DESC LIMIT 20"},
			{Label: "最新存储规则快照", LabelEn: "Latest snapshots", Query: "SELECT id, table_name, batch_id, ts, fields FROM storage_snapshots ORDER BY id DESC LIMIT 20"},
			{Label: "按数据源统计离线队列", LabelEn: "Outbox by sink", Query: "SELECT sink_id, COUNT(*) AS queued, MIN(ts) AS oldest_ts, MAX(ts) AS newest_ts FROM outbox_points GROUP BY sink_id"},
			{Label: "最近 20 条配方下发", LabelEn: "Recent recipe downloads", Query: "SELECT id, recipe_name, actor, ok, ts FROM recipe_downloads ORDER BY ts DESC LIMIT 20"},
		},
		Available: true,
		Capabilities: Capabilities{
			Read:          true,
			Snapshots:     true,
			Alarms:        false,
			Retention:     false,
			SchemaInspect: true,
			QueryExplorer: true,
			Purge:         false,
		},
		Fields:        []ParamFieldSpec{},
		DefaultParams: map[string]any{},
	}
}

func (sqliteDriver) Validate(_ map[string]any) error { return nil }

func (sqliteDriver) Open(_ SinkConfig, deps RuntimeDeps) (Backend, error) {
	return &sqliteBackend{
		stateDB: deps.StateDB,
		state:   deps.State,
	}, nil
}

type sqliteBackend struct {
	stateDB *db.DB
	state   *db.Batch
}

func (b *sqliteBackend) Endpoint() string {
	if b.stateDB == nil || b.stateDB.Path == "" {
		return "memory://gateway.db"
	}
	return "sqlite://" + filepath.Base(b.stateDB.Path)
}

func (b *sqliteBackend) DatabaseName() string {
	if b.stateDB == nil || b.stateDB.Path == "" {
		return "gateway.db (in-memory)"
	}
	return filepath.Base(b.stateDB.Path)
}

func (b *sqliteBackend) Close() error { return nil }

func (b *sqliteBackend) TestConnection(ctx context.Context) TestReport {
	started := time.Now()
	if b.stateDB == nil {
		return TestReport{
			OK:        false,
			LatencyMs: time.Since(started).Milliseconds(),
			Error:     "local SQLite state database is not attached",
			Steps:     []TestStep{{Name: "ping", Label: "本地库检查", OK: false, Detail: "内存模式运行，未挂载磁盘 SQLite"}},
		}
	}
	s1 := time.Now()
	var version string
	err := b.stateDB.RO().QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&version)
	l1 := time.Since(s1).Milliseconds()
	if err != nil {
		return TestReport{
			OK: false, LatencyMs: time.Since(started).Milliseconds(), Error: err.Error(),
			Steps: []TestStep{{Name: "ping", Label: "SQLite 读池检查", OK: false, LatencyMs: l1, Detail: err.Error()}},
		}
	}
	var journal string
	_ = b.stateDB.RO().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal)
	sizeDetail := "内存数据库"
	if info, statErr := os.Stat(b.stateDB.Path); statErr == nil {
		sizeDetail = fmt.Sprintf("WAL=%s，文件大小 %.2f MB", journal, float64(info.Size())/(1024*1024))
	}
	return TestReport{
		OK:        true,
		LatencyMs: time.Since(started).Milliseconds(),
		Version:   "SQLite " + version,
		Steps: []TestStep{
			{Name: "ping", Label: "只读连接池", OK: true, LatencyMs: l1, Detail: "SQLite " + version},
			{Name: "storage", Label: "本地存储文件", OK: true, LatencyMs: 0, Detail: sizeDetail},
		},
	}
}

func (b *sqliteBackend) InitSchema(_ context.Context) error { return nil }

// WritePoints 由既有 historyStore 写入，避免重复持久化。
func (b *sqliteBackend) WritePoints(_ context.Context, _ []Point) error { return nil }

// WriteAlarms 由既有 alarmManager 写入，避免重复持久化。
func (b *sqliteBackend) WriteAlarms(_ context.Context, _ []AlarmEvent) error { return nil }

func (b *sqliteBackend) WriteSnapshot(ctx context.Context, rec SnapshotRecord) error {
	if b.stateDB == nil {
		return fmt.Errorf("local SQLite state database is not available")
	}
	payloadMap := make(map[string]any, len(rec.Fields))
	for _, f := range rec.Fields {
		payloadMap[f.Column] = f.Value
	}
	encoded, err := json.Marshal(payloadMap)
	if err != nil {
		return err
	}
	ts := rec.Timestamp
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	if b.state != nil {
		b.state.Exec(`INSERT INTO storage_snapshots(table_name, batch_id, ts, fields) VALUES (?, ?, ?, ?)`,
			rec.Table, rec.BatchID, ts, string(encoded))
		return nil
	}
	_, err = b.stateDB.ExecContext(ctx, `INSERT INTO storage_snapshots(table_name, batch_id, ts, fields) VALUES (?, ?, ?, ?)`,
		rec.Table, rec.BatchID, ts, string(encoded))
	return err
}

func (b *sqliteBackend) QueryHistory(ctx context.Context, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, error) {
	result := make(map[string][]HistoryPoint, len(tags))
	if b.stateDB == nil {
		return result, nil
	}
	ro := b.stateDB.RO()
	for _, tag := range tags {
		var args []any
		args = append(args, tag.ID)
		query := `SELECT ts, value FROM history_points WHERE tag_id = ?`
		if startMs > 0 {
			query += ` AND ts >= ?`
			args = append(args, startMs)
		}
		if endMs > 0 {
			query += ` AND ts <= ?`
			args = append(args, endMs)
		}
		query += ` ORDER BY ts ASC LIMIT 20000`
		rows, err := ro.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		var rawPts []HistoryPoint
		for rows.Next() {
			var ts int64
			var val float64
			if rows.Scan(&ts, &val) == nil {
				rawPts = append(rawPts, HistoryPoint{TS: ts, Value: val, Min: val, Max: val, Count: 1})
			}
		}
		rows.Close()
		if intervalSec > 0 && len(rawPts) > 0 {
			result[tag.ID] = downsampleHistoryPoints(rawPts, int64(intervalSec)*1000)
		} else {
			result[tag.ID] = rawPts
		}
	}
	return result, nil
}

func (b *sqliteBackend) InspectSchema(ctx context.Context) (SchemaOverview, error) {
	overview := SchemaOverview{
		Database:      b.DatabaseName(),
		Engine:        "sqlite",
		RetentionDays: 7,
		Tables:        []TableInfo{},
		Note:          "网关内置 SQLite 历史表默认保留 7 天（告警 90 天、审计 365 天）",
	}
	if b.stateDB == nil {
		return overview, nil
	}
	ro := b.stateDB.RO()
	var ver string
	if ro.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&ver) == nil {
		overview.Version = "SQLite " + ver
	}
	if info, err := os.Stat(b.stateDB.Path); err == nil {
		overview.SizeBytes = info.Size()
	}
	tracked := []struct {
		name  string
		extra string
	}{
		{"history_points", "内置点位历史（7 天自动清理）"},
		{"storage_snapshots", "存储规则本地快照归档"},
		{"outbox_points", "外置时序库离线补传缓存（点位）"},
		{"outbox_alarms", "外置时序库离线补传缓存（告警）"},
		{"alarm_events", "告警事件历史（90 天）"},
		{"recipe_downloads", "配方下发历史记录"},
		{"config_versions", "网关配置版本快照"},
	}
	for _, tbl := range tracked {
		var count int64
		if err := ro.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl.name).Scan(&count); err == nil {
			overview.Tables = append(overview.Tables, TableInfo{
				Name: tbl.name, Kind: "table", Rows: count, Extra: tbl.extra,
			})
		}
	}
	overview.TableCount = len(overview.Tables)
	return overview, nil
}

func (b *sqliteBackend) QueryReadOnly(ctx context.Context, query string, maxRows int) (*QueryResult, error) {
	if b.stateDB == nil {
		return nil, fmt.Errorf("local SQLite state database is not attached")
	}
	clean, err := ValidateReadOnlyQuery("sqlite", query)
	if err != nil {
		return nil, err
	}
	limit := ClampQueryMaxRows(maxRows)
	started := time.Now()
	rows, err := b.stateDB.RO().QueryContext(ctx, clean)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	resultRows := make([][]any, 0)
	truncated := false
	for rows.Next() {
		if len(resultRows) >= limit {
			truncated = true
			break
		}
		rawVals := make([]any, len(cols))
		scanArgs := make([]any, len(cols))
		for i := range rawVals {
			scanArgs[i] = &rawVals[i]
		}
		if err := rows.Scan(scanArgs...); err != nil {
			return nil, err
		}
		row := make([]any, len(cols))
		for i, v := range rawVals {
			if bts, ok := v.([]byte); ok {
				row[i] = string(bts)
			} else {
				row[i] = v
			}
		}
		resultRows = append(resultRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &QueryResult{
		Columns:    cols,
		Rows:       resultRows,
		RowCount:   len(resultRows),
		Truncated:  truncated,
		DurationMs: time.Since(started).Milliseconds(),
	}, nil
}

func downsampleHistoryPoints(points []HistoryPoint, bucketMs int64) []HistoryPoint {
	if bucketMs <= 0 || len(points) == 0 {
		return points
	}
	type agg struct {
		bucketTS int64
		sum      float64
		min      float64
		max      float64
		count    int
	}
	var buckets []agg
	for _, p := range points {
		b := (p.TS / bucketMs) * bucketMs
		if len(buckets) == 0 || buckets[len(buckets)-1].bucketTS != b {
			buckets = append(buckets, agg{bucketTS: b, sum: p.Value, min: p.Value, max: p.Value, count: 1})
		} else {
			cur := &buckets[len(buckets)-1]
			cur.sum += p.Value
			if p.Value < cur.min {
				cur.min = p.Value
			}
			if p.Value > cur.max {
				cur.max = p.Value
			}
			cur.count++
		}
	}
	out := make([]HistoryPoint, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, HistoryPoint{
			TS: b.bucketTS, Value: b.sum / float64(b.count), Min: b.min, Max: b.max, Count: b.count,
		})
	}
	return out
}
