package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tdengineDriver struct{}

func init() {
	Register(tdengineDriver{})
}

func (tdengineDriver) Kind() string { return "tdengine" }

func (tdengineDriver) Descriptor() DriverDescriptor {
	return DriverDescriptor{
		Kind:          "tdengine",
		DisplayName:   "TDengine",
		Category:      "tsdb",
		Description:   "高性能工业时序数据库，通过 HTTP REST 接口支持超级表自动建子表、原生降采样聚合与 KEEP 数据留存。",
		DescriptionEn: "High-performance IIoT TSDB over HTTP REST with STable auto-subtables, native interval downsampling, and KEEP retention.",
		TargetLabel:   "目标表 / 超级表名",
		TargetLabelEn: "Target Table / STable",
		QueryLanguage: "TDengine SQL",
		QueryTemplates: []QueryTemplate{
			{Label: "最新 20 条点位", LabelEn: "Latest 20 points", Query: "SELECT ts, channel, tag_name, val, quality, str_val FROM factory_bridge.st_factory_equipment ORDER BY ts DESC LIMIT 20"},
			{Label: "查看超级表", LabelEn: "Show STables", Query: "SHOW factory_bridge.STABLES"},
			{Label: "查看数据表", LabelEn: "Show Tables", Query: "SHOW factory_bridge.TABLES"},
			{Label: "查看数据库与版本", LabelEn: "Server version", Query: "SELECT SERVER_VERSION()"},
		},
		Available: true,
		Capabilities: Capabilities{
			Read:          true,
			Snapshots:     true,
			Alarms:        true,
			Retention:     true,
			SchemaInspect: true,
			QueryExplorer: true,
			Purge:         true,
		},
		Fields: []ParamFieldSpec{
			{
				Key: "url", Label: "REST 接口地址", LabelEn: "REST URL", Type: "url", Required: true,
				Placeholder: "http://127.0.0.1:6041",
				HelpText:    "taosAdapter HTTP 服务地址，例如 http://127.0.0.1:6041",
				HelpTextEn:  "taosAdapter HTTP endpoint, e.g. http://127.0.0.1:6041",
			},
			{
				Key: "user", Label: "用户名", LabelEn: "Username", Type: "text", Required: true,
				DefaultValue: "root", Placeholder: "root",
			},
			{
				Key: "password", Label: "密码", LabelEn: "Password", Type: "password", Secret: true,
				Placeholder: "留空保持原密码，支持 ${ENV:TDENGINE_PASSWORD}",
				HelpText:    "密码只写不读；支持填 ${ENV:环境变量名} 运行时解析，避免明文落盘",
				HelpTextEn:  "Write-only secret; supports ${ENV:VAR_NAME} runtime interpolation",
			},
			{
				Key: "database", Label: "数据库名", LabelEn: "Database", Type: "text", Required: true,
				DefaultValue: "factory_bridge", Placeholder: "factory_bridge",
			},
			{
				Key: "superTable", Label: "默认超级表 (STable)", LabelEn: "Super Table (STable)", Type: "text",
				DefaultValue: "st_factory_equipment", Placeholder: "st_factory_equipment",
			},
			{
				Key: "keepDays", Label: "默认留存天数 (KEEP)", LabelEn: "Retention (KEEP Days)", Type: "number",
				DefaultValue: 365, Placeholder: "365",
				HelpText: "建库或调整留存策略时生效（单位：天，最小 1 天）",
			},
		},
		DefaultParams: map[string]any{
			"url":        "http://127.0.0.1:6041",
			"user":       "root",
			"database":   "factory_bridge",
			"superTable": "st_factory_equipment",
			"keepDays":   365,
		},
	}
}

func (tdengineDriver) Validate(params map[string]any) error {
	rawURL := ParamString(params, "url", "")
	if rawURL == "" {
		return fmt.Errorf("tdengine url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("tdengine url must be a valid http(s) URL")
	}
	if ParamString(params, "database", "") == "" {
		return fmt.Errorf("tdengine database is required")
	}
	return nil
}

func (tdengineDriver) Open(cfg SinkConfig, _ RuntimeDeps) (Backend, error) {
	if err := (tdengineDriver{}).Validate(cfg.Params); err != nil {
		return nil, err
	}
	b := &tdengineBackend{
		url:          strings.TrimRight(ParamString(cfg.Params, "url", ""), "/"),
		rawEndpoint:  redactEndpoint(ParamRawString(cfg.Params, "url", "")),
		user:         ParamString(cfg.Params, "user", "root"),
		password:     ParamString(cfg.Params, "password", ""),
		database:     safeIdentifier(ParamString(cfg.Params, "database", "factory_bridge")),
		superTable:   safeIdentifier(ParamString(cfg.Params, "superTable", "st_factory_equipment")),
		keepDays:     ParamInt(cfg.Params, "keepDays", 365),
		client:       &http.Client{Timeout: 10 * time.Second},
		ensuredTbls:  make(map[string]bool),
	}
	return b, nil
}

type tdengineBackend struct {
	mu          sync.Mutex
	url         string
	rawEndpoint string
	user        string
	password    string
	database    string
	superTable  string
	keepDays    int
	client      *http.Client
	schemaReady bool
	ensuredTbls map[string]bool
}

func (b *tdengineBackend) Endpoint() string     { return b.rawEndpoint }
func (b *tdengineBackend) DatabaseName() string { return b.database }
func (b *tdengineBackend) Close() error         { return nil }

func (b *tdengineBackend) TestConnection(ctx context.Context) TestReport {
	started := time.Now()
	report := TestReport{Steps: make([]TestStep, 0, 3)}

	// Step 1: HTTP/TCP connectivity + auth + server version
	s1Start := time.Now()
	rows, err := b.queryRows(ctx, "SELECT SERVER_VERSION()")
	s1Latency := time.Since(s1Start).Milliseconds()
	if err != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "auth", Label: "网络连通与认证", OK: false, LatencyMs: s1Latency, Detail: err.Error(),
		})
		report.Error = err.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	ver := ""
	if len(rows) > 0 && len(rows[0]) > 0 {
		ver, _ = rows[0][0].(string)
	}
	report.Version = ver
	report.Steps = append(report.Steps, TestStep{
		Name: "auth", Label: "网络连通与认证", OK: true, LatencyMs: s1Latency, Detail: fmt.Sprintf("TDengine %s", ver),
	})

	// Step 2: database existence check
	s2Start := time.Now()
	dbRows, dbErr := b.queryRows(ctx, "SHOW DATABASES")
	s2Latency := time.Since(s2Start).Milliseconds()
	dbExists := false
	if dbErr == nil {
		for _, r := range dbRows {
			if len(r) > 0 {
				if name, ok := r[0].(string); ok && strings.EqualFold(name, b.database) {
					dbExists = true
					break
				}
			}
		}
	}
	if dbErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "database", Label: "数据库权限检查", OK: false, LatencyMs: s2Latency, Detail: dbErr.Error(),
		})
		report.Error = dbErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	dbDetail := fmt.Sprintf("数据库 %s 已就绪", b.database)
	if !dbExists {
		dbDetail = fmt.Sprintf("数据库 %s 尚未创建（可点击「初始化库表」自动创建）", b.database)
	}
	report.Steps = append(report.Steps, TestStep{
		Name: "database", Label: "数据库检查", OK: true, LatencyMs: s2Latency, Detail: dbDetail,
	})

	// Step 3: super table check (only if database exists)
	if dbExists {
		s3Start := time.Now()
		stRows, stErr := b.queryRows(ctx, fmt.Sprintf("SHOW %s.STABLES", b.database))
		s3Latency := time.Since(s3Start).Milliseconds()
		if stErr != nil {
			report.Steps = append(report.Steps, TestStep{
				Name: "schema", Label: "超级表检查", OK: false, LatencyMs: s3Latency, Detail: stErr.Error(),
			})
		} else {
			stFound := false
			for _, r := range stRows {
				if len(r) > 0 {
					if name, ok := r[0].(string); ok && strings.EqualFold(name, b.superTable) {
						stFound = true
						break
					}
				}
			}
			stDetail := fmt.Sprintf("超级表 %s 已存在（共 %d 张超级表）", b.superTable, len(stRows))
			if !stFound {
				stDetail = fmt.Sprintf("超级表 %s 将在初始化或首次写入时自动创建", b.superTable)
			}
			report.Steps = append(report.Steps, TestStep{
				Name: "schema", Label: "超级表检查", OK: true, LatencyMs: s3Latency, Detail: stDetail,
			})
		}
	}

	report.OK = true
	report.LatencyMs = time.Since(started).Milliseconds()
	return report
}

func (b *tdengineBackend) InitSchema(ctx context.Context) error {
	createSQL := fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s", b.database)
	if b.keepDays > 0 {
		createSQL = fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s KEEP %d", b.database, b.keepDays)
	}
	if err := b.exec(ctx, createSQL); err != nil {
		// Fallback for minimal mock servers or older versions rejecting KEEP syntax
		if fallbackErr := b.exec(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s", b.database)); fallbackErr != nil {
			return err
		}
	}
	sql := fmt.Sprintf(
		"CREATE STABLE IF NOT EXISTS %s.%s (ts TIMESTAMP, val DOUBLE, quality TINYINT, str_val NCHAR(256)) TAGS (channel VARCHAR(64), tag_id VARCHAR(64), tag_name VARCHAR(128), data_type VARCHAR(16))",
		b.database, b.superTable,
	)
	if err := b.exec(ctx, sql); err != nil {
		return err
	}
	b.mu.Lock()
	b.schemaReady = true
	b.mu.Unlock()
	return nil
}

func (b *tdengineBackend) ensureSchema(ctx context.Context) error {
	b.mu.Lock()
	ready := b.schemaReady
	b.mu.Unlock()
	if ready {
		return nil
	}
	return b.InitSchema(ctx)
}

func (b *tdengineBackend) WritePoints(ctx context.Context, points []Point) error {
	if len(points) == 0 {
		return nil
	}
	if err := b.ensureSchema(ctx); err != nil {
		return err
	}
	parts := make([]string, 0, len(points))
	for _, p := range points {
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
			b.database, child, b.database, b.superTable,
			escN(p.Channel, 64), escN(p.TagID, 64), escN(p.TagName, 128), escN(p.DataType, 16),
			p.Timestamp, valExpr, p.Quality, escN(p.StrVal, 256)))
	}
	if err := b.exec(ctx, "INSERT INTO "+strings.Join(parts, " ")); err != nil {
		b.mu.Lock()
		b.schemaReady = false
		b.mu.Unlock()
		return err
	}
	return nil
}

func (b *tdengineBackend) WriteAlarms(ctx context.Context, events []AlarmEvent) error {
	if len(events) == 0 {
		return nil
	}
	if err := b.ensureSchema(ctx); err != nil {
		return err
	}
	if err := b.exec(ctx, fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s.fb_alarm_events (ts TIMESTAMP, event_id VARCHAR(64), rule_id VARCHAR(64), tag_id VARCHAR(64), tag_name VARCHAR(128), channel VARCHAR(64), state VARCHAR(16), kind VARCHAR(16), threshold DOUBLE, val DOUBLE, message NCHAR(256))",
		b.database,
	)); err != nil {
		return err
	}
	for _, event := range events {
		sql := fmt.Sprintf("INSERT INTO %s.fb_alarm_events VALUES (%d,'%s','%s','%s','%s','%s','%s','%s',%f,%f,'%s')",
			b.database, event.Timestamp,
			escN(event.ID, 64), escN(event.RuleID, 64), escN(event.TagID, 64), escN(event.TagName, 128),
			escN(event.Channel, 64), escN(event.State, 16), escN(event.Kind, 16),
			event.Threshold, event.Value, escN(event.Message, 256))
		if err := b.exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func (b *tdengineBackend) WriteSnapshot(ctx context.Context, rec SnapshotRecord) error {
	if err := b.ensureSchema(ctx); err != nil {
		return err
	}
	table := safeIdentifier(rec.Table)
	if len(rec.Fields) == 0 {
		return nil
	}
	colDefs := make([]string, 0, len(rec.Fields)+1)
	cols := make([]string, 0, len(rec.Fields)+2)
	vals := make([]string, 0, len(rec.Fields)+2)
	tsExpr := "now"
	if rec.Timestamp > 0 {
		tsExpr = strconv.FormatInt(rec.Timestamp, 10)
	}
	cols = append(cols, "ts")
	vals = append(vals, tsExpr)
	if rec.BatchID != "" {
		colDefs = append(colDefs, "`batch_id` NCHAR(128)")
		cols = append(cols, "`batch_id`")
		vals = append(vals, "'"+escN(rec.BatchID, 128)+"'")
	}
	for _, f := range rec.Fields {
		col := safeIdentifier(f.Column)
		colDefs = append(colDefs, fmt.Sprintf("`%s` %s", col, tdSnapshotColType(f.DataType)))
		cols = append(cols, fmt.Sprintf("`%s`", col))
		vals = append(vals, tdSnapshotLiteral(f.Value))
	}

	b.mu.Lock()
	ensured := b.ensuredTbls[table]
	b.mu.Unlock()
	if !ensured {
		if err := b.exec(ctx, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s.%s (ts TIMESTAMP, %s)", b.database, table, strings.Join(colDefs, ", "))); err != nil {
			return err
		}
		b.mu.Lock()
		b.ensuredTbls[table] = true
		b.mu.Unlock()
	}
	if err := b.exec(ctx, fmt.Sprintf("INSERT INTO %s.%s (%s) VALUES (%s)", b.database, table, strings.Join(cols, ","), strings.Join(vals, ","))); err != nil {
		b.mu.Lock()
		delete(b.ensuredTbls, table)
		b.mu.Unlock()
		return err
	}
	return nil
}

func (b *tdengineBackend) QueryHistory(ctx context.Context, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, error) {
	result := make(map[string][]HistoryPoint, len(tags))
	for _, tag := range tags {
		key := tag.ID
		if key == "" {
			key = tag.Name
		}
		child := ChildTableName(key)
		var conditions []string
		if startMs > 0 {
			conditions = append(conditions, fmt.Sprintf("ts >= %d", startMs))
		}
		if endMs > 0 {
			conditions = append(conditions, fmt.Sprintf("ts <= %d", endMs))
		}
		where := ""
		if len(conditions) > 0 {
			where = " WHERE " + strings.Join(conditions, " AND ")
		}
		var sql string
		if intervalSec > 0 {
			sql = fmt.Sprintf("SELECT _wstart, AVG(val), MIN(val), MAX(val), COUNT(val) FROM %s.%s%s INTERVAL(%ds) ORDER BY _wstart ASC LIMIT %d",
				b.database, child, where, intervalSec, maxQueryPoints)
		} else {
			sql = fmt.Sprintf("SELECT ts, val, quality, str_val FROM %s.%s%s ORDER BY ts ASC LIMIT %d",
				b.database, child, where, maxQueryPoints)
		}
		rows, err := b.queryRows(ctx, sql)
		if err != nil {
			if isTableNotExistErr(err) {
				result[tag.ID] = []HistoryPoint{}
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

func (b *tdengineBackend) InspectSchema(ctx context.Context) (SchemaOverview, error) {
	overview := SchemaOverview{
		Database:      b.database,
		Engine:        "tdengine",
		RetentionDays: b.keepDays,
		Tables:        []TableInfo{},
	}
	if verRows, err := b.queryRows(ctx, "SELECT SERVER_VERSION()"); err == nil && len(verRows) > 0 && len(verRows[0]) > 0 {
		overview.Version, _ = verRows[0][0].(string)
	}
	// Query KEEP days from SHOW DATABASES (column layout differs by TDengine 2.x/3.x; inspect headers if available)
	if meta, rows, err := b.queryMetaRows(ctx, "SHOW DATABASES"); err == nil {
		keepIdx := findColIndex(meta, "keep")
		for _, r := range rows {
			if len(r) == 0 {
				continue
			}
			if name, ok := r[0].(string); ok && strings.EqualFold(name, b.database) {
				if keepIdx >= 0 && keepIdx < len(r) {
					if days := parseKeepDays(r[keepIdx]); days > 0 {
						overview.RetentionDays = days
					}
				}
				break
			}
		}
	}
	if meta, stRows, err := b.queryMetaRows(ctx, fmt.Sprintf("SHOW %s.STABLES", b.database)); err == nil {
		tablesIdx := findColIndex(meta, "tables")
		for _, r := range stRows {
			if len(r) == 0 {
				continue
			}
			name, _ := r[0].(string)
			subCnt := 0
			if tablesIdx >= 0 && tablesIdx < len(r) {
				if n, ok := numberInt64(r[tablesIdx]); ok {
					subCnt = int(n)
				}
			}
			overview.SubtableCount += subCnt
			overview.Tables = append(overview.Tables, TableInfo{
				Name: name, Kind: "stable", Subtables: subCnt,
			})
		}
	}
	if _, tblRows, err := b.queryMetaRows(ctx, fmt.Sprintf("SHOW %s.TABLES", b.database)); err == nil {
		overview.TableCount = len(tblRows)
		// Include up to 50 non-subtable / snapshot tables to keep payload compact
		shown := 0
		for _, r := range tblRows {
			if len(r) == 0 || shown >= 50 {
				continue
			}
			name, _ := r[0].(string)
			if strings.HasPrefix(name, "tb_") {
				continue
			}
			overview.Tables = append(overview.Tables, TableInfo{
				Name: name, Kind: "table",
			})
			shown++
		}
	}
	return overview, nil
}

func (b *tdengineBackend) ApplyRetention(ctx context.Context, policy RetentionConfig) error {
	if policy.KeepDays < 1 {
		return fmt.Errorf("keepDays must be >= 1")
	}
	if err := b.exec(ctx, fmt.Sprintf("ALTER DATABASE %s KEEP %d", b.database, policy.KeepDays)); err != nil {
		return err
	}
	b.mu.Lock()
	b.keepDays = policy.KeepDays
	b.mu.Unlock()
	return nil
}

func (b *tdengineBackend) Purge(ctx context.Context) error {
	if err := b.exec(ctx, "DROP DATABASE IF EXISTS "+b.database); err != nil {
		return fmt.Errorf("drop database: %w", err)
	}
	b.mu.Lock()
	b.schemaReady = false
	b.ensuredTbls = make(map[string]bool)
	b.mu.Unlock()
	return b.InitSchema(ctx)
}

func (b *tdengineBackend) QueryReadOnly(ctx context.Context, query string, maxRows int) (*QueryResult, error) {
	clean, err := ValidateReadOnlyQuery("tdengine", query)
	if err != nil {
		return nil, err
	}
	limit := ClampQueryMaxRows(maxRows)
	started := time.Now()
	cols, rows, err := b.queryMetaRows(ctx, clean)
	if err != nil {
		return nil, err
	}
	truncated := false
	if len(rows) > limit {
		rows = rows[:limit]
		truncated = true
	}
	if cols == nil {
		cols = []string{}
	}
	if rows == nil {
		rows = [][]any{}
	}
	return &QueryResult{
		Columns:    cols,
		Rows:       rows,
		RowCount:   len(rows),
		Truncated:  truncated,
		DurationMs: time.Since(started).Milliseconds(),
	}, nil
}

func (b *tdengineBackend) exec(ctx context.Context, sql string) error {
	_, err := b.queryResponse(ctx, sql)
	return err
}

func (b *tdengineBackend) queryRows(ctx context.Context, sql string) ([][]any, error) {
	_, rows, err := b.queryMetaRows(ctx, sql)
	return rows, err
}

func (b *tdengineBackend) queryMetaRows(ctx context.Context, sql string) ([]string, [][]any, error) {
	raw, err := b.queryResponse(ctx, sql)
	if err != nil {
		return nil, nil, err
	}
	var payload struct {
		ColumnMeta [][]any `json:"column_meta"`
		Head       []string `json:"head"`
		Data       [][]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, err
	}
	cols := payload.Head
	if len(cols) == 0 && len(payload.ColumnMeta) > 0 {
		cols = make([]string, 0, len(payload.ColumnMeta))
		for _, m := range payload.ColumnMeta {
			if len(m) > 0 {
				s, _ := m[0].(string)
				cols = append(cols, s)
			}
		}
	}
	return cols, payload.Data, nil
}

func (b *tdengineBackend) queryResponse(ctx context.Context, sql string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url+"/rest/sql", bytes.NewBufferString(sql))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(b.user+":"+b.password)))
	response, err := b.client.Do(req)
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

func tdSnapshotColType(dataType string) string {
	switch dataType {
	case "Bool":
		return "BOOL"
	case "String":
		return "NCHAR(256)"
	default:
		return "DOUBLE"
	}
}

func tdSnapshotLiteral(value any) string {
	switch v := value.(type) {
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		return "'" + escN(v, 256) + "'"
	default:
		return "NULL"
	}
}

func findColIndex(cols []string, want string) int {
	for i, c := range cols {
		if strings.EqualFold(c, want) {
			return i
		}
	}
	return -1
}

func parseKeepDays(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		// TDengine 3.x may return "3650d,3650d,3650d" or "3650"
		first := strings.Split(t, ",")[0]
		first = strings.TrimSuffix(strings.TrimSpace(first), "d")
		if n, err := strconv.Atoi(first); err == nil {
			return n
		}
	}
	return 0
}

func redactEndpoint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}
