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
	"sort"
	"strconv"
	"strings"
	"time"
)

type iotdbDriver struct{}

func init() {
	Register(iotdbDriver{})
}

func (iotdbDriver) Kind() string { return "iotdb" }

func (iotdbDriver) Descriptor() DriverDescriptor {
	return DriverDescriptor{
		Kind:          "iotdb",
		DisplayName:   "Apache IoTDB",
		Category:      "tsdb",
		Description:   "通过 IoTDB REST v2 HTTP 接口写入对齐时间序列（insertAlignedTablet），支持原生 GROUP BY 降采样与 TTL 留存管理。",
		DescriptionEn: "Writes aligned timeseries via IoTDB REST v2 HTTP API with native GROUP BY downsampling and TTL retention.",
		TargetLabel:   "目标时间序列组名",
		TargetLabelEn: "Target Snapshot Series",
		QueryLanguage: "IoTDB SQL",
		QueryTemplates: []QueryTemplate{
			{Label: "查看最新 20 条点位", LabelEn: "Latest 20 points", Query: "SELECT val, quality, str_val FROM root.factory_bridge.** ORDER BY time DESC LIMIT 20"},
			{Label: "查看设备列表", LabelEn: "Show Devices", Query: "SHOW DEVICES root.factory_bridge.** LIMIT 50"},
			{Label: "统计时间序列数", LabelEn: "Count Timeseries", Query: "COUNT TIMESERIES root.factory_bridge.**"},
			{Label: "查看数据库与版本", LabelEn: "Show Version", Query: "SHOW VERSION"},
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
				Placeholder: "http://127.0.0.1:18080",
				HelpText:    "IoTDB DataNode REST v2 服务地址（需在 iotdb-datanode.properties 开启 enable_rest_service=true）",
				HelpTextEn:  "IoTDB REST v2 endpoint (enable_rest_service=true in iotdb-datanode.properties)",
			},
			{
				Key: "user", Label: "用户名", LabelEn: "Username", Type: "text", Required: true,
				DefaultValue: "root", Placeholder: "root",
			},
			{
				Key: "password", Label: "密码", LabelEn: "Password", Type: "password", Secret: true,
				Placeholder: "留空保持原密码，支持 ${ENV:IOTDB_PASSWORD}",
				HelpText:    "密码只写不读；支持填 ${ENV:环境变量名} 运行时解析，避免明文落盘",
				HelpTextEn:  "Write-only secret; supports ${ENV:VAR_NAME} runtime interpolation",
			},
			{
				Key: "database", Label: "根数据库名 (root.xxx)", LabelEn: "Database Name (root.xxx)", Type: "text", Required: true,
				DefaultValue: "factory_bridge", Placeholder: "factory_bridge",
				HelpText: "自动规范化为 root.<database>，例如 factory_bridge → root.factory_bridge",
			},
			{
				Key: "keepDays", Label: "TTL 留存天数", LabelEn: "TTL Retention (Days)", Type: "number",
				DefaultValue: 365, Placeholder: "365",
				HelpText: "初始化或调整留存时执行 SET TTL TO root.<db> <ms>（单位：天）",
			},
		},
		DefaultParams: map[string]any{
			"url":      "http://127.0.0.1:18080",
			"user":     "root",
			"database": "factory_bridge",
			"keepDays": 365,
		},
	}
}

func (iotdbDriver) Validate(params map[string]any) error {
	rawURL := ParamString(params, "url", "")
	if rawURL == "" {
		return fmt.Errorf("iotdb url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("iotdb url must be a valid http(s) URL")
	}
	if ParamString(params, "database", "") == "" {
		return fmt.Errorf("iotdb database is required")
	}
	return nil
}

func (iotdbDriver) Open(cfg SinkConfig, _ RuntimeDeps) (Backend, error) {
	if err := (iotdbDriver{}).Validate(cfg.Params); err != nil {
		return nil, err
	}
	dbName := strings.TrimPrefix(ParamString(cfg.Params, "database", "factory_bridge"), "root.")
	dbRoot := "root." + iotdbNodeName(dbName)
	keepDays := ParamInt(cfg.Params, "keepDays", 365)
	if keepDays <= 0 {
		keepDays = 365
	}
	return &iotdbBackend{
		baseURL:     strings.TrimRight(ParamString(cfg.Params, "url", ""), "/"),
		rawEndpoint: redactEndpoint(ParamRawString(cfg.Params, "url", "")),
		user:        ParamString(cfg.Params, "user", "root"),
		password:    ParamString(cfg.Params, "password", "root"),
		dbRoot:      dbRoot,
		keepDays:    keepDays,
		client:      &http.Client{Timeout: 12 * time.Second},
	}, nil
}

type iotdbBackend struct {
	baseURL     string
	rawEndpoint string
	user        string
	password    string
	dbRoot      string
	keepDays    int
	client      *http.Client
}

type iotdbQueryResp struct {
	Expressions []string `json:"expressions"`
	ColumnNames []string `json:"column_names"`
	Timestamps  []int64  `json:"timestamps"`
	Values      [][]any  `json:"values"`
	Code        int      `json:"code"`
	Message     string   `json:"message"`
}

func (b *iotdbBackend) Endpoint() string     { return b.rawEndpoint }
func (b *iotdbBackend) DatabaseName() string { return b.dbRoot }
func (b *iotdbBackend) Close() error         { return nil }

func (b *iotdbBackend) TestConnection(ctx context.Context) TestReport {
	started := time.Now()
	report := TestReport{Steps: make([]TestStep, 0, 3)}

	// Step 1: /ping reachability
	s1 := time.Now()
	pingErr := b.ping(ctx)
	l1 := time.Since(s1).Milliseconds()
	if pingErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "ping", Label: "REST 服务连通性", OK: false, LatencyMs: l1, Detail: pingErr.Error(),
		})
		report.Error = pingErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	report.Steps = append(report.Steps, TestStep{
		Name: "ping", Label: "REST 服务连通性", OK: true, LatencyMs: l1, Detail: "/ping 响应正常",
	})

	// Step 2: Basic Auth + SHOW VERSION
	s2 := time.Now()
	verResp, verErr := b.query(ctx, "SHOW VERSION")
	l2 := time.Since(s2).Milliseconds()
	if verErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "auth", Label: "认证与版本检查", OK: false, LatencyMs: l2, Detail: verErr.Error(),
		})
		report.Error = verErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	ver := firstCellString(verResp, 0, 0)
	if ver == "" {
		ver = "1.x"
	}
	report.Version = "IoTDB " + ver
	report.Steps = append(report.Steps, TestStep{
		Name: "auth", Label: "认证与版本检查", OK: true, LatencyMs: l2, Detail: report.Version,
	})

	// Step 3: SHOW DATABASES root.<db>
	s3 := time.Now()
	dbResp, dbErr := b.query(ctx, "SHOW DATABASES "+b.dbRoot)
	l3 := time.Since(s3).Milliseconds()
	if dbErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "database", Label: "数据库路径检查", OK: false, LatencyMs: l3, Detail: dbErr.Error(),
		})
		report.Error = dbErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	exists := iotdbRowCount(dbResp) > 0
	detail := fmt.Sprintf("数据库 %s 尚未创建（可点击「初始化库表」自动创建）", b.dbRoot)
	if exists {
		ttlDays := extractIoTDBTTLDays(dbResp)
		if ttlDays > 0 {
			detail = fmt.Sprintf("数据库 %s 已就绪（TTL %d 天）", b.dbRoot, ttlDays)
		} else {
			detail = fmt.Sprintf("数据库 %s 已就绪", b.dbRoot)
		}
	}
	report.Steps = append(report.Steps, TestStep{
		Name: "database", Label: "数据库路径检查", OK: true, LatencyMs: l3, Detail: detail,
	})

	report.OK = true
	report.LatencyMs = time.Since(started).Milliseconds()
	return report
}

func (b *iotdbBackend) InitSchema(ctx context.Context) error {
	if err := b.nonQuery(ctx, "CREATE DATABASE "+b.dbRoot); err != nil && !isIoTDBAlreadyExistsErr(err) {
		return err
	}
	if b.keepDays > 0 {
		ttlMs := int64(b.keepDays) * 86400 * 1000
		if err := b.nonQuery(ctx, fmt.Sprintf("SET TTL TO %s %d", b.dbRoot, ttlMs)); err != nil {
			return err
		}
	}
	return nil
}

func (b *iotdbBackend) WritePoints(ctx context.Context, points []Point) error {
	if len(points) == 0 {
		return nil
	}
	grouped := make(map[string][]Point)
	for _, p := range points {
		tagID := p.TagID
		if tagID == "" {
			tagID = p.TagName
		}
		dev := iotdbDevicePath(b.dbRoot, p.Channel, tagID)
		grouped[dev] = append(grouped[dev], p)
	}
	devices := make([]string, 0, len(grouped))
	for dev := range grouped {
		devices = append(devices, dev)
	}
	sort.Strings(devices)

	for _, dev := range devices {
		pts := grouped[dev]
		sort.Slice(pts, func(i, j int) bool { return pts[i].Timestamp < pts[j].Timestamp })
		n := len(pts)
		timestamps := make([]int64, n)
		vals := make([]any, n)
		quals := make([]any, n)
		strs := make([]any, n)
		for i, p := range pts {
			ts := p.Timestamp
			if ts <= 0 {
				ts = time.Now().UnixMilli()
			}
			timestamps[i] = ts
			if p.DataType == "String" && p.StrVal != "" {
				vals[i] = nil
			} else {
				vals[i] = p.Value
			}
			quals[i] = p.Quality
			strs[i] = p.StrVal
		}
		tablet := map[string]any{
			"device":       dev,
			"is_aligned":   true,
			"timestamps":   timestamps,
			"measurements": []string{"val", "quality", "str_val"},
			"data_types":   []string{"DOUBLE", "INT32", "TEXT"},
			"values":       [][]any{vals, quals, strs},
		}
		if err := b.insertAlignedTablet(ctx, tablet); err != nil {
			return err
		}
	}
	return nil
}

func (b *iotdbBackend) WriteAlarms(ctx context.Context, events []AlarmEvent) error {
	if len(events) == 0 {
		return nil
	}
	sorted := append([]AlarmEvent(nil), events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Timestamp < sorted[j].Timestamp })
	n := len(sorted)
	timestamps := make([]int64, n)
	colEventID := make([]any, n)
	colRuleID := make([]any, n)
	colTagID := make([]any, n)
	colTagName := make([]any, n)
	colChannel := make([]any, n)
	colState := make([]any, n)
	colKind := make([]any, n)
	colThreshold := make([]any, n)
	colVal := make([]any, n)
	colMsg := make([]any, n)
	for i, ev := range sorted {
		ts := ev.Timestamp
		if ts <= 0 {
			ts = time.Now().UnixMilli()
		}
		timestamps[i] = ts
		colEventID[i] = ev.ID
		colRuleID[i] = ev.RuleID
		colTagID[i] = ev.TagID
		colTagName[i] = ev.TagName
		colChannel[i] = ev.Channel
		colState[i] = ev.State
		colKind[i] = ev.Kind
		colThreshold[i] = ev.Threshold
		colVal[i] = ev.Value
		colMsg[i] = ev.Message
	}
	tablet := map[string]any{
		"device":       b.dbRoot + ".fb_alarm_events",
		"is_aligned":   true,
		"timestamps":   timestamps,
		"measurements": []string{"event_id", "rule_id", "tag_id", "tag_name", "channel", "state", "kind", "threshold", "val", "message"},
		"data_types":   []string{"TEXT", "TEXT", "TEXT", "TEXT", "TEXT", "TEXT", "TEXT", "DOUBLE", "DOUBLE", "TEXT"},
		"values":       [][]any{colEventID, colRuleID, colTagID, colTagName, colChannel, colState, colKind, colThreshold, colVal, colMsg},
	}
	return b.insertAlignedTablet(ctx, tablet)
}

func (b *iotdbBackend) WriteSnapshot(ctx context.Context, rec SnapshotRecord) error {
	if len(rec.Fields) == 0 {
		return nil
	}
	dev := b.dbRoot + ".snapshots." + iotdbNodeName(rec.Table)
	ts := rec.Timestamp
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	measurements := make([]string, 0, len(rec.Fields)+1)
	dataTypes := make([]string, 0, len(rec.Fields)+1)
	values := make([][]any, 0, len(rec.Fields)+1)
	if rec.BatchID != "" {
		measurements = append(measurements, "batch_id")
		dataTypes = append(dataTypes, "TEXT")
		values = append(values, []any{rec.BatchID})
	}
	for _, f := range rec.Fields {
		measurements = append(measurements, iotdbNodeName(f.Column))
		dt, v := iotdbTypedValue(f.DataType, f.Value)
		dataTypes = append(dataTypes, dt)
		values = append(values, []any{v})
	}
	tablet := map[string]any{
		"device":       dev,
		"is_aligned":   true,
		"timestamps":   []int64{ts},
		"measurements": measurements,
		"data_types":   dataTypes,
		"values":       values,
	}
	return b.insertAlignedTablet(ctx, tablet)
}

func (b *iotdbBackend) QueryHistory(ctx context.Context, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, error) {
	result := make(map[string][]HistoryPoint, len(tags))
	nowMs := time.Now().UnixMilli()
	qStart, qEnd := startMs, endMs
	if qEnd <= 0 {
		qEnd = nowMs
	}
	if qStart <= 0 {
		qStart = qEnd - 3600*1000
	}
	for _, tag := range tags {
		key := tag.ID
		if key == "" {
			key = tag.Name
		}
		dev := iotdbDevicePath(b.dbRoot, tag.ChannelID, key)
		var sql string
		if intervalSec > 0 {
			sql = fmt.Sprintf(
				"SELECT AVG(val), MIN_VALUE(val), MAX_VALUE(val), COUNT(val) FROM %s GROUP BY ([%d, %d), %ds) LIMIT %d",
				dev, qStart, qEnd, intervalSec, maxQueryPoints,
			)
		} else {
			sql = fmt.Sprintf(
				"SELECT val, quality, str_val FROM %s WHERE time >= %d AND time <= %d LIMIT %d",
				dev, qStart, qEnd, maxQueryPoints,
			)
		}
		resp, err := b.query(ctx, sql)
		if err != nil {
			if isIoTDBMissingPathErr(err) {
				result[tag.ID] = []HistoryPoint{}
				continue
			}
			return nil, err
		}
		result[tag.ID] = parseIoTDBHistoryResp(resp, intervalSec > 0)
	}
	return result, nil
}

func (b *iotdbBackend) InspectSchema(ctx context.Context) (SchemaOverview, error) {
	overview := SchemaOverview{
		Database:      b.dbRoot,
		Engine:        "iotdb",
		RetentionDays: b.keepDays,
		Tables:        []TableInfo{},
	}
	if verResp, err := b.query(ctx, "SHOW VERSION"); err == nil {
		if v := firstCellString(verResp, 0, 0); v != "" {
			overview.Version = "IoTDB " + v
		}
	}
	if dbResp, err := b.query(ctx, "SHOW DATABASES "+b.dbRoot); err == nil {
		if days := extractIoTDBTTLDays(dbResp); days > 0 {
			overview.RetentionDays = days
		}
	}
	if cntResp, err := b.query(ctx, "COUNT TIMESERIES "+b.dbRoot+".**"); err == nil {
		if n, ok := iotdbCellInt64(cntResp, 0, 0); ok {
			overview.SubtableCount = int(n)
		}
	}
	if devResp, err := b.query(ctx, "SHOW DEVICES "+b.dbRoot+".** LIMIT 50"); err == nil {
		rowCnt := iotdbRowCount(devResp)
		devCol := iotdbFindCol(devResp, "Device")
		if devCol < 0 {
			devCol = 0
		}
		alignCol := iotdbFindCol(devResp, "IsAligned")
		for i := 0; i < rowCnt; i++ {
			devName := firstCellString(devResp, devCol, i)
			if devName == "" {
				continue
			}
			extra := "时间序列设备节点"
			if alignCol >= 0 {
				if al := firstCellString(devResp, alignCol, i); al != "" {
					extra = "Aligned=" + al
				}
			}
			overview.Tables = append(overview.Tables, TableInfo{
				Name:  devName,
				Kind:  "timeseries",
				Extra: extra,
			})
		}
		overview.TableCount = len(overview.Tables)
	}
	return overview, nil
}

func (b *iotdbBackend) ApplyRetention(ctx context.Context, policy RetentionConfig) error {
	if policy.KeepDays < 1 {
		return fmt.Errorf("keepDays must be >= 1")
	}
	ttlMs := int64(policy.KeepDays) * 86400 * 1000
	if err := b.nonQuery(ctx, fmt.Sprintf("SET TTL TO %s %d", b.dbRoot, ttlMs)); err != nil {
		return err
	}
	b.keepDays = policy.KeepDays
	return nil
}

func (b *iotdbBackend) Purge(ctx context.Context) error {
	if err := b.nonQuery(ctx, "DELETE DATABASE "+b.dbRoot); err != nil && !isIoTDBMissingPathErr(err) {
		return fmt.Errorf("delete database: %w", err)
	}
	return b.InitSchema(ctx)
}

func (b *iotdbBackend) QueryReadOnly(ctx context.Context, query string, maxRows int) (*QueryResult, error) {
	clean, err := ValidateReadOnlyQuery("iotdb", query)
	if err != nil {
		return nil, err
	}
	limit := ClampQueryMaxRows(maxRows)
	started := time.Now()
	resp, err := b.query(ctx, clean)
	if err != nil {
		return nil, err
	}
	cols := iotdbCols(resp)
	hasTS := len(resp.Timestamps) > 0
	outCols := make([]string, 0, len(cols)+1)
	if hasTS {
		outCols = append(outCols, "Time")
	}
	outCols = append(outCols, cols...)

	rowCount := iotdbRowCount(resp)
	if hasTS && len(resp.Timestamps) > rowCount {
		rowCount = len(resp.Timestamps)
	}
	truncated := false
	if rowCount > limit {
		rowCount = limit
		truncated = true
	}
	rows := make([][]any, 0, rowCount)
	for r := 0; r < rowCount; r++ {
		row := make([]any, 0, len(outCols))
		if hasTS {
			if r < len(resp.Timestamps) {
				row = append(row, resp.Timestamps[r])
			} else {
				row = append(row, nil)
			}
		}
		for c := 0; c < len(cols); c++ {
			if c < len(resp.Values) && r < len(resp.Values[c]) {
				row = append(row, resp.Values[c][r])
			} else {
				row = append(row, nil)
			}
		}
		rows = append(rows, row)
	}
	return &QueryResult{
		Columns:    outCols,
		Rows:       rows,
		RowCount:   len(rows),
		Truncated:  truncated,
		DurationMs: time.Since(started).Milliseconds(),
	}, nil
}

func (b *iotdbBackend) ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL+"/ping", nil)
	if err != nil {
		return err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("iotdb /ping HTTP %d", resp.StatusCode)
	}
	return nil
}

func (b *iotdbBackend) query(ctx context.Context, sql string) (*iotdbQueryResp, error) {
	body, _ := json.Marshal(map[string]string{"sql": sql})
	raw, err := b.postJSON(ctx, "/rest/v2/query", body)
	if err != nil {
		return nil, err
	}
	var resp iotdbQueryResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if resp.Code != 0 && resp.Code != 200 {
		return nil, fmt.Errorf("iotdb %d: %s", resp.Code, resp.Message)
	}
	return &resp, nil
}

func (b *iotdbBackend) nonQuery(ctx context.Context, sql string) error {
	body, _ := json.Marshal(map[string]string{"sql": sql})
	raw, err := b.postJSON(ctx, "/rest/v2/nonQuery", body)
	if err != nil {
		return err
	}
	var status struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &status) == nil && status.Code != 0 && status.Code != 200 {
		return fmt.Errorf("iotdb %d: %s", status.Code, status.Message)
	}
	return nil
}

func (b *iotdbBackend) insertAlignedTablet(ctx context.Context, tablet map[string]any) error {
	body, err := json.Marshal(tablet)
	if err != nil {
		return err
	}
	raw, err := b.postJSON(ctx, "/rest/v2/insertAlignedTablet", body)
	if err != nil {
		return err
	}
	var status struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &status) == nil && status.Code != 0 && status.Code != 200 {
		return fmt.Errorf("iotdb %d: %s", status.Code, status.Message)
	}
	return nil
}

func (b *iotdbBackend) postJSON(ctx context.Context, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(b.user+":"+b.password)))
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errObj struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &errObj) == nil && errObj.Message != "" {
			return nil, fmt.Errorf("iotdb HTTP %d (%d): %s", resp.StatusCode, errObj.Code, errObj.Message)
		}
		return nil, fmt.Errorf("iotdb HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

func iotdbNodeName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "n_default"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "n_" + out
	}
	return out
}

func iotdbDevicePath(dbRoot, channelID, tagID string) string {
	ch := strings.TrimSpace(channelID)
	if ch == "" {
		ch = "tags"
	}
	return dbRoot + "." + iotdbNodeName(ch) + "." + iotdbNodeName(tagID)
}

func iotdbTypedValue(dataType string, val any) (string, any) {
	switch strings.ToLower(dataType) {
	case "bool":
		b, _ := val.(bool)
		return "BOOLEAN", b
	case "string":
		if val == nil {
			return "TEXT", ""
		}
		return "TEXT", fmt.Sprint(val)
	default:
		switch v := val.(type) {
		case float64:
			return "DOUBLE", v
		case int:
			return "DOUBLE", float64(v)
		case int64:
			return "DOUBLE", float64(v)
		case bool:
			if v {
				return "DOUBLE", 1.0
			}
			return "DOUBLE", 0.0
		default:
			return "DOUBLE", 0.0
		}
	}
}

func parseIoTDBHistoryResp(resp *iotdbQueryResp, downsampled bool) []HistoryPoint {
	if resp == nil || len(resp.Timestamps) == 0 || len(resp.Values) == 0 {
		return []HistoryPoint{}
	}
	out := make([]HistoryPoint, 0, len(resp.Timestamps))
	if downsampled {
		avgCol := iotdbFindColContains(resp, "AVG")
		minCol := iotdbFindColContains(resp, "MIN_VALUE")
		maxCol := iotdbFindColContains(resp, "MAX_VALUE")
		cntCol := iotdbFindColContains(resp, "COUNT")
		if avgCol < 0 {
			avgCol = 0
		}
		for i, ts := range resp.Timestamps {
			avg, okAvg := iotdbCellFloat64(resp, avgCol, i)
			if !okAvg {
				continue
			}
			minV, okMin := iotdbCellFloat64(resp, minCol, i)
			if !okMin {
				minV = avg
			}
			maxV, okMax := iotdbCellFloat64(resp, maxCol, i)
			if !okMax {
				maxV = avg
			}
			cnt, okCnt := iotdbCellInt64(resp, cntCol, i)
			if !okCnt || cnt <= 0 {
				cnt = 1
			}
			out = append(out, HistoryPoint{TS: ts, Value: avg, Min: minV, Max: maxV, Count: int(cnt)})
		}
		return out
	}

	valCol := iotdbFindColSuffix(resp, ".val", 0)
	qualCol := iotdbFindColSuffix(resp, ".quality", 1)
	strCol := iotdbFindColSuffix(resp, ".str_val", 2)
	for i, ts := range resp.Timestamps {
		v, okV := iotdbCellFloat64(resp, valCol, i)
		strVal := firstCellString(resp, strCol, i)
		if !okV && strVal == "" {
			continue
		}
		qCode := 0
		if q, okQ := iotdbCellInt64(resp, qualCol, i); okQ {
			qCode = int(q)
		}
		out = append(out, HistoryPoint{
			TS: ts, Value: v, Min: v, Max: v, Count: 1,
			Quality: qualityName(qCode), StrVal: strVal,
		})
	}
	return out
}

func iotdbCols(resp *iotdbQueryResp) []string {
	if len(resp.Expressions) > 0 {
		return resp.Expressions
	}
	return resp.ColumnNames
}

func iotdbFindCol(resp *iotdbQueryResp, name string) int {
	for i, c := range iotdbCols(resp) {
		if strings.EqualFold(c, name) {
			return i
		}
	}
	return -1
}

func iotdbFindColContains(resp *iotdbQueryResp, substr string) int {
	up := strings.ToUpper(substr)
	for i, c := range iotdbCols(resp) {
		if strings.Contains(strings.ToUpper(c), up) {
			return i
		}
	}
	return -1
}

func iotdbFindColSuffix(resp *iotdbQueryResp, suffix string, fallback int) int {
	for i, c := range iotdbCols(resp) {
		if strings.HasSuffix(strings.ToLower(c), suffix) || strings.EqualFold(c, strings.TrimPrefix(suffix, ".")) {
			return i
		}
	}
	if fallback < len(resp.Values) {
		return fallback
	}
	return -1
}

func iotdbRowCount(resp *iotdbQueryResp) int {
	if resp == nil || len(resp.Values) == 0 {
		return 0
	}
	return len(resp.Values[0])
}

func firstCellString(resp *iotdbQueryResp, col, row int) string {
	if resp == nil || col < 0 || col >= len(resp.Values) || row < 0 || row >= len(resp.Values[col]) {
		return ""
	}
	v := resp.Values[col][row]
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func iotdbCellFloat64(resp *iotdbQueryResp, col, row int) (float64, bool) {
	if resp == nil || col < 0 || col >= len(resp.Values) || row < 0 || row >= len(resp.Values[col]) {
		return 0, false
	}
	return numberFloat64(resp.Values[col][row])
}

func iotdbCellInt64(resp *iotdbQueryResp, col, row int) (int64, bool) {
	if resp == nil || col < 0 || col >= len(resp.Values) || row < 0 || row >= len(resp.Values[col]) {
		return 0, false
	}
	return numberInt64(resp.Values[col][row])
}

func extractIoTDBTTLDays(resp *iotdbQueryResp) int {
	ttlCol := iotdbFindCol(resp, "TTL(ms)")
	if ttlCol < 0 {
		ttlCol = iotdbFindColContains(resp, "TTL")
	}
	if ttlCol < 0 || iotdbRowCount(resp) == 0 {
		return 0
	}
	raw := firstCellString(resp, ttlCol, 0)
	if raw == "" || strings.EqualFold(raw, "INF") || strings.EqualFold(raw, "null") {
		return 0
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 {
		days := int(ms / (86400 * 1000))
		if days < 1 {
			days = 1
		}
		return days
	}
	return 0
}

func isIoTDBAlreadyExistsErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already exists") || strings.Contains(msg, "has already been created")
}

func isIoTDBMissingPathErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "does not exist") || strings.Contains(msg, "path") && strings.Contains(msg, "not exist")
}
