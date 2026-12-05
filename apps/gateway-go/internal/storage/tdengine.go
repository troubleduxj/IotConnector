package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

type Config struct {
	SinkID     string
	URL        string
	User       string
	Password   string
	Database   string
	SuperTable string
	KeepDays   int
	// State/StateDB 非空时队列持久化到 SQLite（G2）；为空时只在内存中排队（测试或未启用存储）。
	// QueueFile/AlarmQueueFile 仅用于首次启动时导入旧 JSON 队列，导入后原文件改名为 .migrated。
	State          *db.Batch
	StateDB        *db.DB
	QueueFile      string
	AlarmQueueFile string
	MaxQueue       int
	SegmentSize    int // 已弃用：SQLite 不需要分段，保留字段以兼容旧调用方
}

type Status struct {
	Engine  string `json:"engine"`
	State   string `json:"state"`
	Queued  int    `json:"queued"`
	Written int    `json:"written"`
	Dropped int    `json:"dropped"`
	Error   string `json:"error,omitempty"`
}

type QueryTag struct {
	ID        string
	Name      string
	ChannelID string
}

type HistoryPoint struct {
	TS      int64
	Value   float64
	Min     float64
	Max     float64
	Count   int
	Quality string
	StrVal  string
}

type queuedAlarm struct {
	id    int64
	event AlarmEvent
}

type AlarmEvent struct {
	ID        string
	RuleID    string
	TagID     string
	TagName   string
	Channel   string
	State     string
	Kind      string
	Threshold float64
	Value     float64
	Timestamp int64
	Message   string
}

type point struct {
	id        int64
	TagID     string  `json:"tagId"`
	TagName   string  `json:"tagName"`
	Channel   string  `json:"channel"`
	DataType  string  `json:"dataType"`
	Value     float64 `json:"value"`
	Quality   int     `json:"quality"`
	StrVal    string  `json:"strVal,omitempty"`
	Timestamp int64   `json:"ts"`
}

type Writer struct {
	mu         sync.Mutex
	cfg        Config
	queue      []point
	alarmQueue []queuedAlarm
	nextPoint  int64
	nextAlarm  int64
	status     Status
	client     *http.Client
	// schemaReady 表示本进程已成功建过库表。
	schemaReady bool
}

// Keep recovery writes below TDengine/taosAdapter SQL size limits. The queue
// itself remains durable; only the in-flight statement is bounded.
const maxInsertPoints = 500
const maxQueryPoints = 20000

func New(cfg Config) *Writer {
	if cfg.SinkID == "" {
		cfg.SinkID = "default"
	}
	if cfg.MaxQueue <= 0 {
		cfg.MaxQueue = 100000
	}
	w := &Writer{cfg: cfg, client: &http.Client{Timeout: 10 * time.Second}}
	w.status = Status{Engine: "tdengine", State: "disabled"}
	if cfg.URL != "" {
		w.status.State = "offline"
	}
	w.loadQueue()
	return w
}

// ConfigCopy 返回当前配置副本（内部用于向 Manager 兼容迁移）。
func (w *Writer) ConfigCopy() Config {
	if w == nil {
		return Config{}
	}
	return w.cfg
}

func (w *Writer) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.status
	s.Queued = len(w.queue) + len(w.alarmQueue)
	return s
}

func (w *Writer) Enabled() bool { return w.cfg.URL != "" }

func (w *Writer) ConfigSummary() (string, string) { return w.cfg.URL, w.cfg.Database }

func (w *Writer) Ping(ctx context.Context) error {
	if !w.Enabled() {
		return fmt.Errorf("TDENGINE_URL is not configured")
	}
	return w.query(ctx, "SELECT 1")
}

func (w *Writer) Init(ctx context.Context) error {
	if !w.Enabled() {
		return fmt.Errorf("TDENGINE_URL is not configured")
	}
	return w.ensureSchema(ctx)
}

func (w *Writer) Execute(ctx context.Context, sql string) error {
	if !w.Enabled() {
		return fmt.Errorf("TDENGINE_URL is not configured")
	}
	return w.query(ctx, sql)
}

func (w *Writer) WriteAlarmEvent(ctx context.Context, event AlarmEvent) error {
	if !w.Enabled() {
		return fmt.Errorf("TDENGINE_URL is not configured")
	}
	dbName := safeIdentifier(w.cfg.Database)
	create := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s.alarm_events (ts TIMESTAMP, event_id VARCHAR(64), rule_id VARCHAR(64), tag_id VARCHAR(32), tag_name VARCHAR(128), channel VARCHAR(64), status VARCHAR(8), kind VARCHAR(8), threshold DOUBLE, val DOUBLE, message VARCHAR(200))", dbName)
	if err := w.query(ctx, create); err != nil {
		return err
	}
	insert := fmt.Sprintf("INSERT INTO %s.alarm_events VALUES (%d,'%s','%s','%s','%s','%s','%s','%s',%f,%f,'%s')", dbName, event.Timestamp, escN(event.ID, 64), escN(event.RuleID, 64), escN(event.TagID, 32), escN(event.TagName, 128), escN(event.Channel, 64), escN(event.State, 8), escN(event.Kind, 8), event.Threshold, event.Value, escN(event.Message, 200))
	return w.query(ctx, insert)
}

func (w *Writer) EnqueueAlarmEvent(event AlarmEvent) {
	if !w.Enabled() {
		return
	}
	w.mu.Lock()
	if len(w.alarmQueue) >= w.cfg.MaxQueue {
		w.cfg.State.Exec(`DELETE FROM outbox_alarms WHERE id = ?`, w.alarmQueue[0].id)
		w.alarmQueue = w.alarmQueue[1:]
		w.status.Dropped++
		w.status.Error = "alarm outbox overflow"
	}
	w.nextAlarm++
	w.alarmQueue = append(w.alarmQueue, queuedAlarm{id: w.nextAlarm, event: event})
	if payload, err := json.Marshal(event); err == nil {
		w.cfg.State.Exec(`INSERT INTO outbox_alarms(id, sink_id, payload) VALUES (?, ?, ?)`, w.nextAlarm, w.cfg.SinkID, string(payload))
	}
	w.mu.Unlock()
}

// QueryHistory reads tag history from TDengine v2 subtables named by stable tag.ID.
// When intervalSec > 0, TDengine server-side INTERVAL downsampling (AVG/MIN/MAX/COUNT) is used.
// Missing child tables are tolerated gracefully and returned as empty series.
func (w *Writer) QueryHistory(ctx context.Context, tags []QueryTag, start, end int64, intervalSec int) (map[string][]HistoryPoint, error) {
	result := make(map[string][]HistoryPoint, len(tags))
	if !w.Enabled() {
		return result, fmt.Errorf("TDENGINE_URL is not configured")
	}
	dbName := safeIdentifier(w.cfg.Database)
	for _, tag := range tags {
		if tag.ID == "" {
			continue
		}
		where := ""
		if start > 0 {
			where = fmt.Sprintf(" WHERE ts >= %d", start)
		}
		if end > 0 {
			if where == "" {
				where = " WHERE "
			} else {
				where += " AND "
			}
			where += fmt.Sprintf("ts <= %d", end)
		}
		child := ChildTableName(tag.ID)
		var sql string
		if intervalSec > 0 {
			sql = fmt.Sprintf("SELECT _wstart, AVG(val), MIN(val), MAX(val), COUNT(val) FROM %s.%s%s INTERVAL(%ds) FILL(NONE) LIMIT %d",
				dbName, child, where, intervalSec, maxQueryPoints)
		} else {
			sql = fmt.Sprintf("SELECT ts, val, quality, str_val FROM %s.%s%s ORDER BY ts LIMIT %d",
				dbName, child, where, maxQueryPoints)
		}
		rows, err := w.queryRows(ctx, sql)
		if err != nil {
			if isTableNotExistErr(err) {
				result[tag.ID] = nil
				continue
			}
			return nil, err
		}
		for _, row := range rows {
			if intervalSec > 0 {
				if len(row) < 5 {
					continue
				}
				ts, okTS := numberInt64(row[0])
				avg, okAvg := numberFloat64(row[1])
				minVal, okMin := numberFloat64(row[2])
				maxVal, okMax := numberFloat64(row[3])
				cnt, _ := numberInt64(row[4])
				if okTS && okAvg {
					if !okMin {
						minVal = avg
					}
					if !okMax {
						maxVal = avg
					}
					if cnt <= 0 {
						cnt = 1
					}
					result[tag.ID] = append(result[tag.ID], HistoryPoint{
						TS: ts, Value: avg, Min: minVal, Max: maxVal, Count: int(cnt),
					})
				}
				continue
			}
			if len(row) < 2 {
				continue
			}
			ts, okTS := numberInt64(row[0])
			if !okTS {
				continue
			}
			value, okValue := numberFloat64(row[1])
			qCode := 0
			if len(row) >= 3 {
				if q, ok := numberInt64(row[2]); ok {
					qCode = int(q)
				}
			}
			strVal := ""
			if len(row) >= 4 {
				if s, ok := row[3].(string); ok {
					strVal = s
				}
			}
			if !okValue && strVal == "" {
				continue
			}
			result[tag.ID] = append(result[tag.ID], HistoryPoint{
				TS: ts, Value: value, Min: value, Max: value, Count: 1,
				Quality: qualityName(qCode), StrVal: strVal,
			})
		}
	}
	return result, nil
}

func (w *Writer) Enqueue(tag acquisition.Tag, sample acquisition.Sample) {
	if w.cfg.URL == "" {
		return
	}
	if sample.Value.Number == nil && sample.Value.Bool == nil && sample.Value.String == nil {
		return
	}
	value := 0.0
	strVal := ""
	if sample.Value.Number != nil {
		value = *sample.Value.Number
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return
		}
	} else if sample.Value.Bool != nil {
		if *sample.Value.Bool {
			value = 1
		}
	} else if sample.Value.String != nil {
		strVal = *sample.Value.String
	}
	q := qualityCode(sample.Quality)
	w.mu.Lock()
	if len(w.queue) >= w.cfg.MaxQueue {
		w.cfg.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ? AND id = ?`, w.cfg.SinkID, w.queue[0].id)
		w.queue = w.queue[1:]
		w.status.Dropped++
		w.status.Error = "outbox overflow"
	}
	w.nextPoint++
	p := point{
		id:        w.nextPoint,
		TagID:     tag.ID,
		TagName:   tag.Name,
		Channel:   tag.ChannelID,
		DataType:  tag.DataType,
		Value:     value,
		Quality:   q,
		StrVal:    strVal,
		Timestamp: sample.SampledAt,
	}
	w.queue = append(w.queue, p)
	// 每个样本追加一行，O(1)
	w.cfg.State.Exec(`INSERT INTO outbox_points(id, sink_id, tag_id, tag_name, channel, data_type, value, quality, str_val, ts) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.id, w.cfg.SinkID, p.TagID, p.TagName, p.Channel, p.DataType, p.Value, p.Quality, p.StrVal, p.Timestamp)
	w.mu.Unlock()
}

func (w *Writer) Flush(ctx context.Context) error {
	if w.cfg.URL == "" {
		return nil
	}
	w.mu.Lock()
	ready := w.schemaReady
	empty := len(w.queue) == 0 && len(w.alarmQueue) == 0
	w.mu.Unlock()
	if !ready {
		if err := w.ensureSchema(ctx); err != nil {
			w.setError(err)
			return err
		}
		w.mu.Lock()
		w.schemaReady = true
		w.status.State, w.status.Error = "online", ""
		w.mu.Unlock()
	}
	if empty {
		return nil
	}
	w.mu.Lock()
	batchSize := len(w.queue)
	if batchSize > maxInsertPoints {
		batchSize = maxInsertPoints
	}
	batch := append([]point(nil), w.queue[:batchSize]...)
	alarmBatch := append([]queuedAlarm(nil), w.alarmQueue...)
	w.mu.Unlock()
	for _, item := range alarmBatch {
		if err := w.WriteAlarmEvent(ctx, item.event); err != nil {
			w.setError(err)
			return err
		}
	}
	if len(batch) > 0 {
		dbName := safeIdentifier(w.cfg.Database)
		stName := safeIdentifier(w.cfg.SuperTable)
		parts := make([]string, 0, len(batch))
		for _, p := range batch {
			key := p.TagID
			if key == "" {
				key = p.TagName
			}
			child := ChildTableName(key)
			valExpr := fmt.Sprintf("%f", p.Value)
			if p.DataType == "String" && p.StrVal != "" {
				valExpr = "NULL"
			}
			parts = append(parts, fmt.Sprintf("%s.%s USING %s.%s TAGS('%s','%s','%s','%s') VALUES (%d,%s,%d,'%s')",
				dbName, child, dbName, stName,
				escN(p.Channel, 64), escN(p.TagID, 64), escN(p.TagName, 128), escN(p.DataType, 16),
				p.Timestamp, valExpr, p.Quality, escN(p.StrVal, 256)))
		}
		sql := "INSERT INTO " + strings.Join(parts, " ")
		if err := w.query(ctx, sql); err != nil {
			w.setError(err)
			return err
		}
	}
	w.mu.Lock()
	// 发送期间队首可能因溢出被丢弃，按 id 移除已发送的条目，而不是按位置
	if len(alarmBatch) > 0 {
		last := alarmBatch[len(alarmBatch)-1].id
		for len(w.alarmQueue) > 0 && w.alarmQueue[0].id <= last {
			w.alarmQueue = w.alarmQueue[1:]
		}
		w.cfg.State.Exec(`DELETE FROM outbox_alarms WHERE sink_id = ? AND id <= ?`, w.cfg.SinkID, last)
	}
	if len(batch) > 0 {
		last := batch[len(batch)-1].id
		for len(w.queue) > 0 && w.queue[0].id <= last {
			w.queue = w.queue[1:]
		}
		w.cfg.State.Exec(`DELETE FROM outbox_points WHERE sink_id = ? AND id <= ?`, w.cfg.SinkID, last)
	}
	w.status.State, w.status.Error = "online", ""
	w.status.Written += len(batch)
	w.mu.Unlock()
	return nil
}

func (w *Writer) ensureSchema(ctx context.Context) error {
	dbName := safeIdentifier(w.cfg.Database)
	stName := safeIdentifier(w.cfg.SuperTable)
	if err := w.query(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s", dbName)); err != nil {
		return err
	}
	sql := fmt.Sprintf("CREATE STABLE IF NOT EXISTS %s.%s (ts TIMESTAMP, val DOUBLE, quality TINYINT, str_val NCHAR(256)) TAGS (channel VARCHAR(64), tag_id VARCHAR(64), tag_name VARCHAR(128), data_type VARCHAR(16))",
		dbName, stName)
	return w.query(ctx, sql)
}

// ChildTableName derives a rename-proof, 64-bit collision-resistant TDengine subtable name from tag.ID.
func ChildTableName(tagID string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(tagID))
	return fmt.Sprintf("tb_%016x", h.Sum64())
}

func qualityCode(q acquisition.Quality) int {
	switch q {
	case acquisition.QualityUncertain:
		return 1
	case acquisition.QualityBad:
		return 2
	default:
		return 0
	}
}

func qualityName(code int) string {
	switch code {
	case 1:
		return string(acquisition.QualityUncertain)
	case 2:
		return string(acquisition.QualityBad)
	default:
		return string(acquisition.QualityGood)
	}
}

func isTableNotExistErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "table does not exist") ||
		strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "9731") ||
		strings.Contains(msg, "0x2603")
}

func (w *Writer) query(ctx context.Context, sql string) error {
	_, err := w.queryResponse(ctx, sql)
	return err
}

func (w *Writer) queryRows(ctx context.Context, sql string) ([][]any, error) {
	response, err := w.queryResponse(ctx, sql)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data [][]any `json:"data"`
	}
	if err := json.Unmarshal(response, &payload); err != nil {
		return nil, err
	}
	return payload.Data, nil
}

func (w *Writer) queryResponse(ctx context.Context, sql string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(w.cfg.URL, "/")+"/rest/sql", bytes.NewBufferString(sql))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(w.cfg.User+":"+w.cfg.Password)))
	response, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return nil, readErr
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("tdengine HTTP %d", response.StatusCode)
	}
	var result struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Desc string `json:"desc"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	if result.Code != 0 {
		detail := result.Msg
		if detail == "" {
			detail = result.Desc
		}
		return nil, fmt.Errorf("tdengine %d: %s", result.Code, detail)
	}
	return body, nil
}

func (w *Writer) setError(err error) {
	w.mu.Lock()
	// 出错后下次重新确认库表存在（库可能被删除或重建）。
	w.schemaReady = false
	w.status.State = "offline"
	w.status.Error = err.Error()
	w.mu.Unlock()
}

// esc 把值转成可放进 TDengine 单引号字符串字面量的形式。
func esc(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\'':
			b.WriteString(`\'`)
		case r < 0x20 || r == 0x7f:
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// escN 先按列宽截断再转义。
func escN(value string, maxBytes int) string {
	if len(value) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		value = value[:cut]
	}
	return esc(value)
}

func safeIdentifier(value string) string {
	var b strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '_' {
			b.WriteRune(char)
		}
	}
	if b.Len() == 0 {
		return "factory_bridge"
	}
	return b.String()
}

func numberFloat64(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case json.Number:
		n, err := v.Float64()
		return n, err == nil
	default:
		return 0, false
	}
}

func numberInt64(value any) (int64, bool) {
	if text, ok := value.(string); ok {
		if timestamp, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return timestamp.UnixMilli(), true
		}
		if timestamp, err := strconv.ParseInt(text, 10, 64); err == nil {
			return timestamp, true
		}
	}
	n, ok := numberFloat64(value)
	return int64(n), ok
}
