package acquisition

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ProtocolSQLRDB = "SQL / RDB"

// RDBCursorStore 持久化增量游标水位线（基于网关现有 SQLite kv 表，零新增迁移）。
type RDBCursorStore interface {
	GetCursor(ctx context.Context, channelID string) (string, bool)
	SetCursor(ctx context.Context, channelID, value string) error
	DeleteCursor(ctx context.Context, channelID string) error
}

var (
	rdbCursorMu    sync.RWMutex
	rdbCursorStore RDBCursorStore
)

// SetRDBCursorStore 注册全局关系库增量游标持久化存储。
func SetRDBCursorStore(store RDBCursorStore) {
	rdbCursorMu.Lock()
	rdbCursorStore = store
	rdbCursorMu.Unlock()
}

func currentRDBCursorStore() RDBCursorStore {
	rdbCursorMu.RLock()
	defer rdbCursorMu.RUnlock()
	return rdbCursorStore
}

type rdbConfig struct {
	Engine           string // mysql | mssql | postgres | oracle | sqlite
	Database         string
	FilePath         string
	Username         string
	Password         string
	SSLMode          string
	TLSCAPath        string
	TLSServerName    string
	QueryMode        string // latest_row | incremental | key_value | custom_sql
	Table            string
	OrderByColumn    string
	CursorColumn     string
	StartFrom        string // latest | beginning
	BatchSize        int
	KeyColumn        string
	ValueColumn      string
	TimestampColumn  string
	WhereClause      string
	CustomSQL        string
	QueryTimeoutSec  int
	StaleTimeoutSec  int
	WriteEnabled     bool
	WriteSQLTemplate string
}

func parseRDBConfig(ch Channel) rdbConfig {
	p := ch.Params
	cfg := rdbConfig{
		Engine:           strings.ToLower(paramStr(p, "dbEngine", "mysql")),
		Database:         paramStr(p, "database", ""),
		FilePath:         paramStr(p, "filePath", ""),
		Username:         paramStr(p, "username", ""),
		Password:         paramStr(p, "password", ""),
		SSLMode:          strings.ToLower(paramStr(p, "sslMode", "disable")),
		TLSCAPath:        paramStr(p, "tlsCaPath", ""),
		TLSServerName:    paramStr(p, "tlsServerName", ""),
		QueryMode:        strings.ToLower(paramStr(p, "queryMode", "latest_row")),
		Table:            paramStr(p, "table", ""),
		OrderByColumn:    paramStr(p, "orderByColumn", ""),
		CursorColumn:     paramStr(p, "cursorColumn", ""),
		StartFrom:        strings.ToLower(paramStr(p, "startFrom", "latest")),
		BatchSize:        paramInt(p, "batchSize", 50),
		KeyColumn:        paramStr(p, "keyColumn", "tag_name"),
		ValueColumn:      paramStr(p, "valueColumn", "tag_value"),
		TimestampColumn:  paramStr(p, "timestampColumn", ""),
		WhereClause:      paramStr(p, "whereClause", ""),
		CustomSQL:        paramStr(p, "customSql", ""),
		QueryTimeoutSec:  paramInt(p, "queryTimeoutSec", 5),
		StaleTimeoutSec:  paramInt(p, "staleTimeoutSec", 0),
		WriteEnabled:     paramBool(p, "writeEnabled", false),
		WriteSQLTemplate: paramStr(p, "writeSqlTemplate", ""),
	}
	if cfg.BatchSize < 1 {
		cfg.BatchSize = 50
	}
	if cfg.BatchSize > 500 {
		cfg.BatchSize = 500
	}
	if cfg.QueryTimeoutSec < 1 {
		cfg.QueryTimeoutSec = 5
	}
	if cfg.QueryTimeoutSec > 30 {
		cfg.QueryTimeoutSec = 30
	}
	return cfg
}

func paramBool(p map[string]any, key string, fallback bool) bool {
	if p == nil {
		return fallback
	}
	switch v := p[key].(type) {
	case bool:
		return v
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		if lower == "true" || lower == "1" {
			return true
		}
		if lower == "false" || lower == "0" {
			return false
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	}
	return fallback
}

func paramStr(p map[string]any, key, fallback string) string {
	if p == nil {
		return fallback
	}
	if s, ok := p[key].(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

func paramInt(p map[string]any, key string, fallback int) int {
	if p == nil {
		return fallback
	}
	switch v := p[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

// RDBIntrospectTable 描述外部关系库中的一张表或视图。
type RDBIntrospectTable struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// RDBIntrospectColumn 描述数据表中的一列及其推荐的网关数据类型与位号地址。
type RDBIntrospectColumn struct {
	Name              string `json:"name"`
	SQLType           string `json:"sqlType"`
	SuggestedDataType string `json:"suggestedDataType"`
	SuggestedAddress  string `json:"suggestedAddress"`
}

// RDBIntrospectResult 为元数据发现接口返回结果。
type RDBIntrospectResult struct {
	Engine  string                `json:"engine"`
	Tables  []RDBIntrospectTable  `json:"tables,omitempty"`
	Table   string                `json:"table,omitempty"`
	Columns []RDBIntrospectColumn `json:"columns,omitempty"`
	Preview []map[string]any      `json:"preview,omitempty"`
}

// IntrospectRDB 连接外部关系库，发现表列表或指定表的列元数据与前 5 行样本预览。
func IntrospectRDB(ctx context.Context, ch Channel, table string) (*RDBIntrospectResult, error) {
	cfg := parseRDBConfig(ch)
	dialect, err := getRDBDialect(cfg.Engine)
	if err != nil {
		return nil, err
	}
	dsn, err := dialect.buildDSN(ch, cfg)
	if err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open(dialect.driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dialect.engine, err)
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)

	qCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.QueryTimeoutSec)*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(qCtx); err != nil {
		return nil, fmt.Errorf("connect %s failed: %w", dialect.engine, err)
	}

	res := &RDBIntrospectResult{Engine: dialect.engine}
	table = strings.TrimSpace(table)
	if table == "" {
		q, args := dialect.listTablesSQL(cfg.Database)
		rows, err := sqlDB.QueryContext(qCtx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("list tables: %w", err)
		}
		defer rows.Close()
		res.Tables = []RDBIntrospectTable{}
		for rows.Next() {
			var name, kind string
			if rows.Scan(&name, &kind) == nil && name != "" {
				res.Tables = append(res.Tables, RDBIntrospectTable{Name: name, Type: kind})
			}
		}
		return res, rows.Err()
	}

	previewSQL, err := dialect.previewTableSQL(table, 5)
	if err != nil {
		return nil, err
	}
	rows, err := sqlDB.QueryContext(qCtx, previewSQL)
	if err != nil {
		return nil, fmt.Errorf("preview table %s: %w", table, err)
	}
	defer rows.Close()

	colNames, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	colTypes, _ := rows.ColumnTypes()
	res.Table = table
	res.Preview = []map[string]any{}

	sampleByCol := make(map[string]any, len(colNames))
	for rows.Next() {
		rawVals := make([]any, len(colNames))
		scanArgs := make([]any, len(colNames))
		for i := range rawVals {
			scanArgs[i] = &rawVals[i]
		}
		if err := rows.Scan(scanArgs...); err != nil {
			return nil, err
		}
		rowMap := make(map[string]any, len(colNames))
		for i, col := range colNames {
			v := normalizeSQLCell(rawVals[i])
			rowMap[col] = v
			if _, exists := sampleByCol[col]; !exists && v != nil {
				sampleByCol[col] = v
			}
		}
		res.Preview = append(res.Preview, rowMap)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res.Columns = make([]RDBIntrospectColumn, 0, len(colNames))
	for i, col := range colNames {
		dbType := ""
		if i < len(colTypes) && colTypes[i] != nil {
			dbType = colTypes[i].DatabaseTypeName()
		}
		res.Columns = append(res.Columns, RDBIntrospectColumn{
			Name:              col,
			SQLType:           dbType,
			SuggestedDataType: inferGatewayDataType(dbType, sampleByCol[col]),
			SuggestedAddress:  "col:" + col,
		})
	}
	return res, nil
}

type rdbDriver struct {
	channel   Channel
	cfg       rdbConfig
	dialect   rdbDialect
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)
	cursors   RDBCursorStore

	mu          sync.Mutex
	db          *sql.DB
	writeDB     *sql.DB
	cursor      string
	cursorReady bool
	cancel      context.CancelFunc
	done        chan struct{}
}

func newRDBDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	cfg := parseRDBConfig(channel)
	dialect, _ := getRDBDialect(cfg.Engine)
	return &rdbDriver{
		channel:   channel,
		cfg:       cfg,
		dialect:   dialect,
		tags:      append([]Tag(nil), tags...),
		publish:   publish,
		setStatus: setStatus,
		cursors:   currentRDBCursorStore(),
	}
}

func (d *rdbDriver) ensureDB(ctx context.Context) (*sql.DB, error) {
	d.mu.Lock()
	if d.db != nil {
		db := d.db
		d.mu.Unlock()
		return db, nil
	}
	d.mu.Unlock()

	dialect, err := getRDBDialect(d.cfg.Engine)
	if err != nil {
		return nil, err
	}
	dsn, err := dialect.buildDSN(d.channel, d.cfg)
	if err != nil {
		return nil, err
	}
	opened, err := sql.Open(dialect.driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dialect.engine, err)
	}
	// 严格保护外部设备关系库：最大 2 连接，5 分钟回收
	opened.SetMaxOpenConns(2)
	opened.SetMaxIdleConns(1)
	opened.SetConnMaxLifetime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(d.cfg.QueryTimeoutSec)*time.Second)
	defer cancel()
	if err := opened.PingContext(pingCtx); err != nil {
		_ = opened.Close()
		return nil, err
	}

	d.mu.Lock()
	if d.db != nil {
		_ = opened.Close()
		db := d.db
		d.mu.Unlock()
		return db, nil
	}
	d.dialect = dialect
	d.db = opened
	d.mu.Unlock()
	return opened, nil
}

func (d *rdbDriver) closeDB() {
	d.mu.Lock()
	db := d.db
	wdb := d.writeDB
	d.db = nil
	d.writeDB = nil
	d.mu.Unlock()
	if db != nil {
		_ = db.Close()
	}
	if wdb != nil {
		_ = wdb.Close()
	}
}

func (d *rdbDriver) ensureWriteDB(ctx context.Context) (*sql.DB, error) {
	if d.dialect.engine != "sqlite" {
		return d.ensureDB(ctx)
	}
	d.mu.Lock()
	if d.writeDB != nil {
		wdb := d.writeDB
		d.mu.Unlock()
		return wdb, nil
	}
	d.mu.Unlock()

	dialect, err := getRDBDialect(d.cfg.Engine)
	if err != nil {
		return nil, err
	}
	dsn, err := dialect.buildWriteDSN(d.channel, d.cfg)
	if err != nil {
		return nil, err
	}
	opened, err := sql.Open(dialect.driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open writable sqlite: %w", err)
	}
	opened.SetMaxOpenConns(1)
	opened.SetMaxIdleConns(1)
	opened.SetConnMaxLifetime(5 * time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(d.cfg.QueryTimeoutSec)*time.Second)
	defer cancel()
	if err := opened.PingContext(pingCtx); err != nil {
		_ = opened.Close()
		return nil, err
	}
	d.mu.Lock()
	if d.writeDB != nil {
		_ = opened.Close()
		wdb := d.writeDB
		d.mu.Unlock()
		return wdb, nil
	}
	d.writeDB = opened
	d.mu.Unlock()
	return opened, nil
}

func (d *rdbDriver) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()

	go func() {
		defer close(d.done)
		defer d.closeDB()
		// 关系库采集周期最低 1000ms，避免高频压垮外部设备数据库
		runPollLoop(runCtx, d.channel, time.Second, d.tags, d.Read, d.publish, d.setStatus)
	}()
	return nil
}

func (d *rdbDriver) Stop(_ context.Context) error {
	d.mu.Lock()
	cancel := d.cancel
	done := d.done
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	d.closeDB()
	return nil
}

func (d *rdbDriver) Write(ctx context.Context, tag Tag, val Value) error {
	if !d.cfg.WriteEnabled {
		return fmt.Errorf("SQL / RDB 通道当前为只读采集模式，禁止回写外部关系数据库（管理员可开启受控参数化反写模板）")
	}
	dialect, err := getRDBDialect(d.cfg.Engine)
	if err != nil {
		return err
	}
	query, args, err := CompileRDBWriteTemplate(d.cfg.WriteSQLTemplate, dialect, tag, val, time.Now())
	if err != nil {
		return err
	}
	db, err := d.ensureWriteDB(ctx)
	if err != nil {
		return err
	}
	qCtx, cancel := context.WithTimeout(ctx, time.Duration(d.cfg.QueryTimeoutSec)*time.Second)
	defer cancel()

	started := time.Now()
	if d.channel.ID != "" {
		note := fmt.Sprintf("SQL WRITE (%s) %s | args=%v", tag.Name, truncateSQLNote(query, 180), args)
		recordFrameWithNote(d.channel.ID, "TX", []byte(query), note)
	}
	res, err := db.ExecContext(qCtx, query, args...)
	if err != nil {
		if d.channel.ID != "" {
			errMsg := "WRITE ERR: " + err.Error()
			recordFrameWithNote(d.channel.ID, "RX", []byte(errMsg), truncateSQLNote(errMsg, 180))
		}
		if isSQLConnClosedErr(err) {
			d.closeDB()
		}
		return fmt.Errorf("RDB 受控反写执行失败: %w", err)
	}
	affected, _ := res.RowsAffected()
	if d.channel.ID != "" {
		summary := fmt.Sprintf("WRITE OK rowsAffected=%d %dms", affected, time.Since(started).Milliseconds())
		recordFrameWithNote(d.channel.ID, "RX", []byte(summary), summary)
	}
	return nil
}

func (d *rdbDriver) Test(ctx context.Context, tags []Tag) error {
	dialect, err := getRDBDialect(d.cfg.Engine)
	if err != nil {
		return err
	}
	dsn, err := dialect.buildDSN(d.channel, d.cfg)
	if err != nil {
		return err
	}
	opened, err := sql.Open(dialect.driverName, dsn)
	if err != nil {
		return err
	}
	defer opened.Close()
	opened.SetMaxOpenConns(1)

	qCtx, cancel := context.WithTimeout(ctx, time.Duration(d.cfg.QueryTimeoutSec)*time.Second)
	defer cancel()
	if err := opened.PingContext(qCtx); err != nil {
		return err
	}
	// 验证已配置的采集模式（SQL 语法 / 表权限）
	if d.cfg.WriteEnabled {
		if _, err := ValidateRDBWriteTemplate(d.cfg.WriteSQLTemplate); err != nil {
			return err
		}
	}
	if d.cfg.QueryMode == "custom_sql" {
		if _, err := ValidateRDBReadOnlySQL(d.cfg.CustomSQL); err != nil {
			return err
		}
		return nil
	}
	if d.cfg.Table != "" {
		previewSQL, err := dialect.previewTableSQL(d.cfg.Table, 1)
		if err != nil {
			return err
		}
		rows, err := opened.QueryContext(qCtx, previewSQL)
		if err != nil {
			return fmt.Errorf("table %s check failed: %w", d.cfg.Table, err)
		}
		_ = rows.Close()
	}
	_ = tags
	return nil
}

func (d *rdbDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	db, err := d.ensureDB(ctx)
	if err != nil {
		return nil, err
	}
	qCtx, cancel := context.WithTimeout(ctx, time.Duration(d.cfg.QueryTimeoutSec)*time.Second)
	defer cancel()

	var samples []Sample
	switch d.cfg.QueryMode {
	case "incremental":
		samples, err = d.readIncremental(qCtx, db, tags)
	case "key_value":
		samples, err = d.readKeyValue(qCtx, db, tags)
	case "custom_sql":
		samples, err = d.readCustomSQL(qCtx, db, tags)
	default:
		samples, err = d.readLatestRow(qCtx, db, tags)
	}
	if err != nil {
		// 连接级错误时重置连接池，便于下轮重连
		if isSQLConnClosedErr(err) {
			d.closeDB()
		}
		return nil, err
	}
	return samples, nil
}

func (d *rdbDriver) readLatestRow(ctx context.Context, db *sql.DB, tags []Tag) ([]Sample, error) {
	if d.cfg.Table == "" {
		return nil, fmt.Errorf("宽表最新行模式须配置目标表名 (table)")
	}
	whereClause, err := ValidateRDBWhereClause(d.cfg.WhereClause)
	if err != nil {
		return nil, err
	}
	cols := collectRequiredColumns(tags, d.cfg.TimestampColumn, "")
	query, err := d.dialect.buildLatestRowSQL(d.cfg.Table, cols, d.cfg.OrderByColumn, whereClause)
	if err != nil {
		return nil, err
	}
	rows, err := d.execRecordedQuery(ctx, db, query)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return d.mapRowToSamples(rows[0], tags), nil
}

func (d *rdbDriver) readIncremental(ctx context.Context, db *sql.DB, tags []Tag) ([]Sample, error) {
	if d.cfg.Table == "" || d.cfg.CursorColumn == "" {
		return nil, fmt.Errorf("增量游标模式须配置表名 (table) 与递增游标列 (cursorColumn)")
	}
	whereClause, err := ValidateRDBWhereClause(d.cfg.WhereClause)
	if err != nil {
		return nil, err
	}

	cursor, hasCursor, err := d.ensureCursorInitialized(ctx, db, whereClause)
	if err != nil {
		return nil, err
	}

	cols := collectRequiredColumns(tags, d.cfg.TimestampColumn, d.cfg.CursorColumn)
	query, err := d.dialect.buildIncrementalSQL(d.cfg.Table, cols, d.cfg.CursorColumn, hasCursor, d.cfg.BatchSize, whereClause)
	if err != nil {
		return nil, err
	}
	var args []any
	if hasCursor {
		args = append(args, parseCursorArg(cursor))
	}
	rows, err := d.execRecordedQuery(ctx, db, query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}

	out := make([]Sample, 0, len(rows)*len(tags))
	lastCursor := cursor
	for _, row := range rows {
		out = append(out, d.mapRowToSamples(row, tags)...)
		if cv, ok := lookupRowCI(row, d.cfg.CursorColumn); ok && cv != nil {
			lastCursor = formatCursorValue(cv)
		}
	}
	if lastCursor != "" && lastCursor != cursor {
		d.saveCursor(ctx, lastCursor)
	}
	return out, nil
}

func (d *rdbDriver) ensureCursorInitialized(ctx context.Context, db *sql.DB, whereClause string) (string, bool, error) {
	d.mu.Lock()
	if d.cursorReady {
		cur := d.cursor
		d.mu.Unlock()
		return cur, cur != "", nil
	}
	d.mu.Unlock()

	if d.cursors != nil {
		if stored, ok := d.cursors.GetCursor(ctx, d.channel.ID); ok && stored != "" {
			d.mu.Lock()
			d.cursor = stored
			d.cursorReady = true
			d.mu.Unlock()
			return stored, true, nil
		}
	}

	if d.cfg.StartFrom == "beginning" {
		d.mu.Lock()
		d.cursor = ""
		d.cursorReady = true
		d.mu.Unlock()
		return "", false, nil
	}

	// 默认 startFrom=latest：首次启动先定位当前最大水位线，避免灌入历史积压老数据
	maxSQL, err := d.dialect.buildMaxCursorSQL(d.cfg.Table, d.cfg.CursorColumn, whereClause)
	if err != nil {
		return "", false, err
	}
	var rawMax any
	if err := db.QueryRowContext(ctx, maxSQL).Scan(&rawMax); err != nil && err != sql.ErrNoRows {
		return "", false, err
	}
	initial := ""
	if norm := normalizeSQLCell(rawMax); norm != nil {
		initial = formatCursorValue(norm)
	}
	d.saveCursor(ctx, initial)
	return initial, initial != "", nil
}

func (d *rdbDriver) saveCursor(ctx context.Context, val string) {
	d.mu.Lock()
	d.cursor = val
	d.cursorReady = true
	d.mu.Unlock()
	if d.cursors != nil && val != "" {
		_ = d.cursors.SetCursor(ctx, d.channel.ID, val)
	}
}

func (d *rdbDriver) readKeyValue(ctx context.Context, db *sql.DB, tags []Tag) ([]Sample, error) {
	if d.cfg.Table == "" || d.cfg.KeyColumn == "" || d.cfg.ValueColumn == "" {
		return nil, fmt.Errorf("纵表 KV 模式须配置表名 (table)、键列 (keyColumn) 与值列 (valueColumn)")
	}
	whereClause, err := ValidateRDBWhereClause(d.cfg.WhereClause)
	if err != nil {
		return nil, err
	}
	keyToTags := make(map[string][]Tag, len(tags))
	keys := make([]any, 0, len(tags))
	for _, tag := range tags {
		k := extractKVKey(tag.Address)
		if k == "" {
			continue
		}
		if _, exists := keyToTags[k]; !exists {
			keys = append(keys, k)
		}
		keyToTags[k] = append(keyToTags[k], tag)
	}
	if len(keys) == 0 {
		return nil, nil
	}

	query, err := d.dialect.buildKeyValueSQL(d.cfg.Table, d.cfg.KeyColumn, d.cfg.ValueColumn, d.cfg.TimestampColumn, len(keys), whereClause)
	if err != nil {
		return nil, err
	}
	rows, err := d.execRecordedQuery(ctx, db, query, keys...)
	if err != nil {
		return nil, err
	}

	nowMs := time.Now().UnixMilli()
	out := make([]Sample, 0, len(tags))
	for _, row := range rows {
		rawKey, ok := lookupRowCI(row, d.cfg.KeyColumn)
		if !ok || rawKey == nil {
			continue
		}
		keyStr := fmt.Sprint(rawKey)
		matchedTags := keyToTags[keyStr]
		if len(matchedTags) == 0 {
			continue
		}
		rawVal, _ := lookupRowCI(row, d.cfg.ValueColumn)
		sampleTS, quality := d.resolveRowTimestampAndQuality(row, nowMs)
		for _, tag := range matchedTags {
			val, ok := convertRDBValue(rawVal, tag)
			q := quality
			if !ok {
				q = QualityBad
			}
			out = append(out, Sample{
				TagID: tag.ID, Value: val, Quality: q, SampledAt: sampleTS, ReceivedAt: nowMs,
			})
		}
	}
	return out, nil
}

func (d *rdbDriver) readCustomSQL(ctx context.Context, db *sql.DB, tags []Tag) ([]Sample, error) {
	clean, err := ValidateRDBReadOnlySQL(d.cfg.CustomSQL)
	if err != nil {
		return nil, err
	}
	var args []any
	query := clean
	if strings.Contains(query, "{{cursor}}") {
		cursor, _, _ := d.ensureCursorInitialized(ctx, db, "")
		idx := 1
		for strings.Contains(query, "{{cursor}}") {
			query = strings.Replace(query, "{{cursor}}", d.dialect.placeholder(idx), 1)
			args = append(args, parseCursorArg(cursor))
			idx++
		}
	}
	rows, err := d.execRecordedQuery(ctx, db, query, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	out := make([]Sample, 0, len(rows)*len(tags))
	lastCursor := ""
	for _, row := range rows {
		out = append(out, d.mapRowToSamples(row, tags)...)
		if d.cfg.CursorColumn != "" {
			if cv, ok := lookupRowCI(row, d.cfg.CursorColumn); ok && cv != nil {
				lastCursor = formatCursorValue(cv)
			}
		}
	}
	if lastCursor != "" {
		d.saveCursor(ctx, lastCursor)
	}
	return out, nil
}

func truncateSQLNote(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func (d *rdbDriver) execRecordedQuery(ctx context.Context, db *sql.DB, query string, args ...any) ([]map[string]any, error) {
	started := time.Now()
	if d.channel.ID != "" {
		note := fmt.Sprintf("SQL (%s) %s", d.cfg.QueryMode, truncateSQLNote(query, 180))
		if len(args) > 0 {
			note = fmt.Sprintf("%s | args=%v", note, args)
		}
		recordFrameWithNote(d.channel.ID, "TX", []byte(query), note)
	}
	sqlRows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		if d.channel.ID != "" {
			errMsg := "ERR: " + err.Error()
			recordFrameWithNote(d.channel.ID, "RX", []byte(errMsg), truncateSQLNote(errMsg, 180))
		}
		return nil, err
	}
	defer sqlRows.Close()

	cols, err := sqlRows.Columns()
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, 8)
	for sqlRows.Next() {
		rawVals := make([]any, len(cols))
		scanArgs := make([]any, len(cols))
		for i := range rawVals {
			scanArgs[i] = &rawVals[i]
		}
		if err := sqlRows.Scan(scanArgs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, col := range cols {
			row[col] = normalizeSQLCell(rawVals[i])
		}
		result = append(result, row)
	}
	if err := sqlRows.Err(); err != nil {
		return nil, err
	}
	if d.channel.ID != "" {
		summary := fmt.Sprintf("OK rows=%d cols=%d %dms", len(result), len(cols), time.Since(started).Milliseconds())
		recordFrameWithNote(d.channel.ID, "RX", []byte(summary), summary)
	}
	return result, nil
}

func (d *rdbDriver) mapRowToSamples(row map[string]any, tags []Tag) []Sample {
	nowMs := time.Now().UnixMilli()
	sampleTS, baseQuality := d.resolveRowTimestampAndQuality(row, nowMs)
	out := make([]Sample, 0, len(tags))
	for _, tag := range tags {
		colName, jsonPath := parseColumnAddress(tag.Address)
		if colName == "" {
			continue
		}
		raw, found := lookupRowCI(row, colName)
		if !found {
			out = append(out, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: sampleTS, ReceivedAt: nowMs})
			continue
		}
		if jsonPath != "" {
			raw, found = extractJSONField(raw, jsonPath)
			if !found {
				out = append(out, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: sampleTS, ReceivedAt: nowMs})
				continue
			}
		}
		val, ok := convertRDBValue(raw, tag)
		q := baseQuality
		if !ok {
			q = QualityBad
		}
		out = append(out, Sample{
			TagID: tag.ID, Value: val, Quality: q, SampledAt: sampleTS, ReceivedAt: nowMs,
		})
	}
	return out
}

func (d *rdbDriver) resolveRowTimestampAndQuality(row map[string]any, nowMs int64) (int64, Quality) {
	if d.cfg.TimestampColumn == "" {
		return nowMs, QualityGood
	}
	rawTS, ok := lookupRowCI(row, d.cfg.TimestampColumn)
	if !ok || rawTS == nil {
		return nowMs, QualityGood
	}
	tsMs, parsed := parseRowTimestampMs(rawTS)
	if !parsed {
		return nowMs, QualityGood
	}
	if d.cfg.StaleTimeoutSec > 0 && nowMs-tsMs > int64(d.cfg.StaleTimeoutSec)*1000 {
		return tsMs, QualityUncertain
	}
	return tsMs, QualityGood
}

func collectRequiredColumns(tags []Tag, tsCol, cursorCol string) []string {
	seen := map[string]bool{}
	var cols []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		lower := strings.ToLower(name)
		if name != "" && !seen[lower] {
			seen[lower] = true
			cols = append(cols, name)
		}
	}
	for _, t := range tags {
		col, _ := parseColumnAddress(t.Address)
		add(col)
	}
	add(tsCol)
	add(cursorCol)
	return cols
}

func parseColumnAddress(addr string) (col string, jsonPath string) {
	trimmed := strings.TrimSpace(addr)
	for _, prefix := range []string{"col:", "sql:", "COL:", "SQL:"} {
		if strings.HasPrefix(trimmed, prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
			break
		}
	}
	if idx := strings.IndexByte(trimmed, '#'); idx >= 0 {
		return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:])
	}
	return trimmed, ""
}

func extractKVKey(addr string) string {
	trimmed := strings.TrimSpace(addr)
	for _, prefix := range []string{"kv:", "KV:"} {
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	return trimmed
}

func lookupRowCI(row map[string]any, col string) (any, bool) {
	if v, ok := row[col]; ok {
		return v, true
	}
	for k, v := range row {
		if strings.EqualFold(k, col) {
			return v, true
		}
	}
	return nil, false
}

func extractJSONField(raw any, path string) (any, bool) {
	var text string
	switch v := raw.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		return nil, false
	}
	var obj any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return nil, false
	}
	cur := obj
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func normalizeSQLCell(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case []byte:
		return string(t)
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	default:
		return t
	}
}

func convertRDBValue(raw any, tag Tag) (Value, bool) {
	if raw == nil {
		return Value{}, false
	}
	switch strings.ToLower(tag.DataType) {
	case "bool":
		switch v := raw.(type) {
		case bool:
			return BoolValue(v), true
		case int64:
			return BoolValue(v != 0), true
		case float64:
			return BoolValue(v != 0), true
		case string:
			lower := strings.ToLower(strings.TrimSpace(v))
			if lower == "true" || lower == "1" || lower == "on" || lower == "yes" {
				return BoolValue(true), true
			}
			if lower == "false" || lower == "0" || lower == "off" || lower == "no" {
				return BoolValue(false), true
			}
			return Value{}, false
		default:
			return Value{}, false
		}
	case "string":
		return StringValue(fmt.Sprint(raw)), true
	default:
		var num float64
		switch v := raw.(type) {
		case float64:
			num = v
		case float32:
			num = float64(v)
		case int64:
			num = float64(v)
		case int32:
			num = float64(v)
		case int:
			num = float64(v)
		case uint64:
			num = float64(v)
		case bool:
			if v {
				num = 1
			}
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return Value{}, false
			}
			num = f
		default:
			f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
			if err != nil {
				return Value{}, false
			}
			num = f
		}
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return Value{}, false
		}
		scale := tag.Scale
		if scale == 0 {
			scale = 1
		}
		return NumberValue(num*scale + tag.Offset), true
	}
}

func parseRowTimestampMs(raw any) (int64, bool) {
	switch v := raw.(type) {
	case time.Time:
		return v.UnixMilli(), true
	case int64:
		if v > 1e12 {
			return v, true
		}
		if v > 1e9 {
			return v * 1000, true
		}
		return 0, false
	case float64:
		iv := int64(v)
		if iv > 1e12 {
			return iv, true
		}
		if iv > 1e9 {
			return iv * 1000, true
		}
		return 0, false
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999", "2006-01-02 15:04:05"} {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.UnixMilli(), true
			}
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return parseRowTimestampMs(n)
		}
		return 0, false
	default:
		return 0, false
	}
}

func parseCursorArg(cursor string) any {
	if n, err := strconv.ParseInt(cursor, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(cursor, 64); err == nil {
		return f
	}
	return cursor
}

func formatCursorValue(v any) string {
	switch t := v.(type) {
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprint(t)
	}
}

func inferGatewayDataType(sqlType string, sample any) string {
	up := strings.ToUpper(sqlType)
	switch {
	case strings.Contains(up, "BOOL") || strings.Contains(up, "BIT"):
		return "Bool"
	case strings.Contains(up, "INT"):
		return "Int32"
	case strings.Contains(up, "FLOAT") || strings.Contains(up, "DOUBLE") || strings.Contains(up, "REAL") || strings.Contains(up, "DECIMAL") || strings.Contains(up, "NUMERIC"):
		return "Float"
	case strings.Contains(up, "CHAR") || strings.Contains(up, "TEXT") || strings.Contains(up, "TIME") || strings.Contains(up, "DATE") || strings.Contains(up, "JSON") || strings.Contains(up, "UUID"):
		return "String"
	}
	switch sample.(type) {
	case bool:
		return "Bool"
	case int, int32, int64:
		return "Int32"
	case float32, float64:
		return "Float"
	default:
		return "String"
	}
}

func isSQLConnClosedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "bad connection") || strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection refused") || strings.Contains(msg, "closed") ||
		strings.Contains(msg, "eof")
}
