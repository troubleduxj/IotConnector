package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/shadow"
)

// 状态持久化（G3）。写入经 db.Batch 合并为定时事务；未配置 SQLite 时只保留内存数据（测试）。

const (
	historyPointsPerTag = 20000
	alarmHistoryLimit   = 200
	historyRetention    = 7 * 24 * time.Hour
	alarmRetention      = 90 * 24 * time.Hour
)

// stateStore 把 Server 的历史缓冲与告警历史挂到 SQLite 上。
type stateStore struct {
	db    *db.DB
	batch *db.Batch
}

// loadHistory 从 SQLite 读回每个位号最近 historyPointsPerTag 个点；库中没有数据且存在旧
// history.jsonl 时导入它，落盘后原文件改名为 .migrated。
func (st *stateStore) loadHistory(ctx context.Context, legacyPath string) map[string][]historyPoint {
	values := map[string][]historyPoint{}
	if st == nil || st.db == nil {
		return values
	}
	var existing int
	_ = st.db.RO().QueryRowContext(ctx, `SELECT COUNT(*) FROM history_points`).Scan(&existing)
	if existing == 0 && legacyPath != "" {
		st.importLegacyHistory(ctx, legacyPath)
	}
	rows, err := st.db.RO().QueryContext(ctx, `SELECT tag_id, ts, value FROM (
        SELECT tag_id, ts, value, ROW_NUMBER() OVER (PARTITION BY tag_id ORDER BY ts DESC) AS rn FROM history_points)
        WHERE rn <= ? ORDER BY tag_id, ts`, historyPointsPerTag)
	if err != nil {
		return values
	}
	defer rows.Close()
	for rows.Next() {
		var tagID string
		var point historyPoint
		if rows.Scan(&tagID, &point.TS, &point.Value) == nil {
			values[tagID] = append(values[tagID], point)
		}
	}
	return values
}

func (st *stateStore) importLegacyHistory(ctx context.Context, path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	cutoff := time.Now().Add(-historyRetention).UnixMilli()
	imported, expired, malformed := 0, 0, 0
	for scanner.Scan() {
		var point persistedHistoryPoint
		if json.Unmarshal(scanner.Bytes(), &point) != nil || point.TagID == "" {
			malformed++
			continue
		}
		if point.TS < cutoff {
			expired++ // 超出保留期：TDengine 才是长期历史的来源，这里只是近期缓冲
			continue
		}
		st.batch.Exec(`INSERT INTO history_points(tag_id, ts, value) VALUES (?, ?, ?)`, point.TagID, point.TS, point.Value)
		imported++
		if imported%50000 == 0 {
			if st.batch.Flush(ctx) != nil {
				file.Close()
				return
			}
		}
	}
	file.Close()
	if scanner.Err() != nil || st.batch.Flush(ctx) != nil {
		return // 读取或落盘失败时保留原文件，下次启动重试
	}
	log.Printf("history.jsonl imported: %d points, %d skipped as older than %s, %d malformed lines", imported, expired, historyRetention, malformed)
	_ = os.Rename(path, path+".migrated")
}

func (st *stateStore) addHistory(tagID string, point historyPoint) {
	if st == nil {
		return
	}
	st.batch.Exec(`INSERT INTO history_points(tag_id, ts, value) VALUES (?, ?, ?)`, tagID, point.TS, point.Value)
}

func (st *stateStore) saveAlarmEvent(event alarmEvent) {
	if st == nil {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return
	}
	// 确认告警会更新同一事件，用 UPSERT
	st.batch.Exec(`INSERT INTO alarm_events(id, ts, payload) VALUES (?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET payload = excluded.payload`, event.ID, event.TS, string(payload))
}

// loadAlarmHistory 读回最近 limit 条告警事件（新的在前），与内存缓存的顺序一致。
func (st *stateStore) loadAlarmHistory(ctx context.Context, limit int) []alarmEvent {
	if st == nil || st.db == nil {
		return nil
	}
	rows, err := st.db.RO().QueryContext(ctx, `SELECT payload FROM alarm_events ORDER BY ts DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var events []alarmEvent
	for rows.Next() {
		var payload string
		var event alarmEvent
		if rows.Scan(&payload) == nil && json.Unmarshal([]byte(payload), &event) == nil {
			if event.EventID == "" {
				event.EventID = event.ID
			}
			events = append(events, event)
		}
	}
	return events
}

type alarmHistoryFilter struct {
	TagID  string
	State  string
	Start  int64
	End    int64
	Limit  int
	Offset int
}

func (st *stateStore) getAlarmEvent(ctx context.Context, eventID string) (alarmEvent, bool, error) {
	if st == nil || st.db == nil {
		return alarmEvent{}, false, nil
	}
	if err := st.batch.Flush(ctx); err != nil {
		return alarmEvent{}, false, err
	}
	var payload string
	err := st.db.RO().QueryRowContext(ctx, `SELECT payload FROM alarm_events WHERE id = ?`, eventID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return alarmEvent{}, false, nil
	}
	if err != nil {
		return alarmEvent{}, false, err
	}
	var ev alarmEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return alarmEvent{}, false, err
	}
	if ev.EventID == "" {
		ev.EventID = ev.ID
	}
	return ev, true, nil
}

// queryAlarmHistory 保留兼容签名，委托给 queryAlarmHistoryFiltered。
func (st *stateStore) queryAlarmHistory(ctx context.Context, page, pageSize int) ([]alarmEvent, int, error) {
	return st.queryAlarmHistoryFiltered(ctx, alarmHistoryFilter{Limit: pageSize, Offset: page * pageSize})
}

// queryAlarmHistoryFiltered 支持按时间范围、位号、状态筛选与 limit/offset 分页。
func (st *stateStore) queryAlarmHistoryFiltered(ctx context.Context, f alarmHistoryFilter) ([]alarmEvent, int, error) {
	if err := st.batch.Flush(ctx); err != nil {
		return nil, 0, err
	}
	where := []string{}
	args := []any{}
	if f.Start > 0 {
		where = append(where, "ts >= ?")
		args = append(args, f.Start)
	}
	if f.End > 0 {
		where = append(where, "ts <= ?")
		args = append(args, f.End)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}
	// Fast path when no JSON-level filter (tagId/state) is set.
	if f.TagID == "" && f.State == "" {
		var total int
		if err := st.db.RO().QueryRowContext(ctx, `SELECT COUNT(*) FROM alarm_events`+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		qArgs := append(append([]any{}, args...), f.Limit, f.Offset)
		rows, err := st.db.RO().QueryContext(ctx, `SELECT payload FROM alarm_events`+whereSQL+` ORDER BY ts DESC, rowid DESC LIMIT ? OFFSET ?`, qArgs...)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		events := []alarmEvent{}
		for rows.Next() {
			var payload string
			var event alarmEvent
			if rows.Scan(&payload) == nil && json.Unmarshal([]byte(payload), &event) == nil {
				if event.EventID == "" {
					event.EventID = event.ID
				}
				events = append(events, event)
			}
		}
		return events, total, rows.Err()
	}
	// JSON-level filtering over the time-bounded window.
	rows, err := st.db.RO().QueryContext(ctx, `SELECT payload FROM alarm_events`+whereSQL+` ORDER BY ts DESC, rowid DESC`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	matched := make([]alarmEvent, 0, f.Limit)
	total := 0
	for rows.Next() {
		var payload string
		var event alarmEvent
		if rows.Scan(&payload) != nil || json.Unmarshal([]byte(payload), &event) != nil {
			continue
		}
		if event.EventID == "" {
			event.EventID = event.ID
		}
		if f.TagID != "" && event.TagID != f.TagID {
			continue
		}
		if f.State != "" && !strings.EqualFold(event.State, f.State) {
			continue
		}
		if total >= f.Offset && len(matched) < f.Limit {
			matched = append(matched, event)
		}
		total++
	}
	return matched, total, rows.Err()
}

// saveRecipeDownload 将配方下发记录写入独立的 recipe_downloads 表，不污染 config_versions。
func (st *stateStore) saveRecipeDownload(ctx context.Context, record recipeDownload) error {
	if st == nil || st.db == nil {
		return nil
	}
	meta, err := json.Marshal(record)
	if err != nil {
		return err
	}
	okInt := 0
	if record.OK {
		okInt = 1
	}
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO recipe_downloads(id, recipe_id, recipe_name, actor, ok, ts, results) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.RecipeID, record.RecipeName, record.By, okInt, record.At, string(meta))
	if err != nil {
		return err
	}
	// Keep most recent 500 downloads.
	_, _ = st.db.ExecContext(ctx,
		`DELETE FROM recipe_downloads WHERE id NOT IN (SELECT id FROM recipe_downloads ORDER BY ts DESC LIMIT 500)`)
	return nil
}

func (st *stateStore) listRecipeDownloads(ctx context.Context, limit int) ([]recipeDownload, error) {
	if st == nil || st.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := st.db.RO().QueryContext(ctx, `SELECT results FROM recipe_downloads ORDER BY ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []recipeDownload{}
	for rows.Next() {
		var raw string
		var item recipeDownload
		if rows.Scan(&raw) == nil && json.Unmarshal([]byte(raw), &item) == nil {
			out = append(out, item)
		}
	}
	return out, rows.Err()
}

// prune 按保留期清理历史缓冲与告警事件，并把每个位号的点数裁到上限。由 run 定时调用。
func (st *stateStore) prune(ctx context.Context) {
	if st == nil {
		return
	}
	now := time.Now()
	st.batch.Exec(`DELETE FROM history_points WHERE ts < ?`, now.Add(-historyRetention).UnixMilli())
	st.batch.Exec(`DELETE FROM history_points WHERE rowid IN (SELECT rowid FROM (
        SELECT rowid, ROW_NUMBER() OVER (PARTITION BY tag_id ORDER BY ts DESC) AS rn FROM history_points) WHERE rn > ?)`, historyPointsPerTag)
	st.batch.Exec(`DELETE FROM alarm_events WHERE ts < ?`, now.Add(-alarmRetention).UnixMilli())
	_ = st.batch.Flush(ctx)
}

func sortAlarmEventsNewestFirst(events []alarmEvent) {
	sort.SliceStable(events, func(i, j int) bool { return events[i].TS > events[j].TS })
}

// PruneState 按保留期清理历史缓冲与告警事件。
func (s *Server) PruneState(ctx context.Context) { s.state.prune(ctx) }

// newShadowStore 有状态库时用 SQLite（ShadowFile 作为旧文件导入一次），否则退回 JSON 文件。
func newShadowStore(options SecurityOptions) *shadow.Store {
	if options.StateDB != nil && options.State != nil {
		return shadow.NewDB(options.StateDB, options.State, options.ShadowFile, nil)
	}
	return shadow.New(options.ShadowFile, nil)
}
