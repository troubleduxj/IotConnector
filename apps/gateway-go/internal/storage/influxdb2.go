package storage

import (
	"bytes"
	"context"
	"encoding/csv"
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

type influxDB2Driver struct{}

func init() {
	Register(influxDB2Driver{})
}

func (influxDB2Driver) Kind() string { return "influxdb2" }

func (influxDB2Driver) Descriptor() DriverDescriptor {
	return DriverDescriptor{
		Kind:          "influxdb2",
		DisplayName:   "InfluxDB v2",
		Category:      "tsdb",
		Description:   "通过标准 HTTP Line Protocol v2 批量写入，支持 Flux 窗口降采样查询、Measurement 探查与 Bucket 数据留存管理。",
		DescriptionEn: "Writes via HTTP Line Protocol v2 with Flux window downsampling, measurement schema inspection, and Bucket retention.",
		TargetLabel:   "目标 Measurement 名称",
		TargetLabelEn: "Target Measurement Name",
		QueryLanguage: "Flux",
		QueryTemplates: []QueryTemplate{
			{Label: "近 1 小时最新 20 条", LabelEn: "Latest 20 (1h)", Query: "from(bucket: \"factory_bridge\")\n  |> range(start: -1h)\n  |> filter(fn: (r) => r._measurement == \"fb_points\" and r._field == \"val\")\n  |> sort(columns: [\"_time\"], desc: true)\n  |> limit(n: 20)"},
			{Label: "列出全部 Measurements", LabelEn: "List Measurements", Query: "import \"influxdata/influxdb/schema\"\nschema.measurements(bucket: \"factory_bridge\")"},
			{Label: "查看 Buckets", LabelEn: "List Buckets", Query: "buckets()"},
		},
		Available: true,
		Capabilities: Capabilities{
			Read:          true,
			Snapshots:     true,
			Alarms:        true,
			Retention:     true,
			SchemaInspect: true,
			QueryExplorer: true,
			Purge:         false,
		},
		Fields: []ParamFieldSpec{
			{
				Key: "url", Label: "服务地址", LabelEn: "Server URL", Type: "url", Required: true,
				Placeholder: "http://127.0.0.1:8086",
				HelpText:    "InfluxDB v2 HTTP 接口地址，例如 http://127.0.0.1:8086",
				HelpTextEn:  "InfluxDB v2 HTTP endpoint, e.g. http://127.0.0.1:8086",
			},
			{
				Key: "org", Label: "组织 (Org)", LabelEn: "Organization", Type: "text", Required: true,
				DefaultValue: "factory", Placeholder: "factory",
			},
			{
				Key: "bucket", Label: "存储桶 (Bucket)", LabelEn: "Bucket", Type: "text", Required: true,
				DefaultValue: "factory_bridge", Placeholder: "factory_bridge",
			},
			{
				Key: "token", Label: "API Token", LabelEn: "API Token", Type: "password", Required: true, Secret: true,
				Placeholder: "留空保持原 Token，支持 ${ENV:INFLUX_TOKEN}",
				HelpText:    "需具备目标 Bucket 读写权限；支持填 ${ENV:环境变量名} 运行时解析",
				HelpTextEn:  "Requires read/write permission on the target Bucket; supports ${ENV:VAR_NAME}",
			},
			{
				Key: "measurement", Label: "默认 Measurement", LabelEn: "Default Measurement", Type: "text",
				DefaultValue: "fb_points", Placeholder: "fb_points",
			},
			{
				Key: "keepDays", Label: "留存天数 (Retention)", LabelEn: "Retention (Days)", Type: "number",
				DefaultValue: 365, Placeholder: "365",
				HelpText: "创建 Bucket 或调整留存策略时生效（单位：天，0 或空默认 365）",
			},
		},
		DefaultParams: map[string]any{
			"url":         "http://127.0.0.1:8086",
			"org":         "factory",
			"bucket":      "factory_bridge",
			"measurement": "fb_points",
			"keepDays":    365,
		},
	}
}

func (influxDB2Driver) Validate(params map[string]any) error {
	rawURL := ParamString(params, "url", "")
	if rawURL == "" {
		return fmt.Errorf("influxdb2 url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("influxdb2 url must be a valid http(s) URL")
	}
	if ParamString(params, "org", "") == "" {
		return fmt.Errorf("influxdb2 org is required")
	}
	if ParamString(params, "bucket", "") == "" {
		return fmt.Errorf("influxdb2 bucket is required")
	}
	if ParamRawString(params, "token", "") == "" {
		return fmt.Errorf("influxdb2 token is required")
	}
	return nil
}

func (influxDB2Driver) Open(cfg SinkConfig, _ RuntimeDeps) (Backend, error) {
	if err := (influxDB2Driver{}).Validate(cfg.Params); err != nil {
		return nil, err
	}
	measurement := safeIdentifier(ParamString(cfg.Params, "measurement", "fb_points"))
	if measurement == "" {
		measurement = "fb_points"
	}
	keepDays := ParamInt(cfg.Params, "keepDays", 365)
	if keepDays <= 0 {
		keepDays = 365
	}
	return &influxDB2Backend{
		baseURL:     strings.TrimRight(ParamString(cfg.Params, "url", ""), "/"),
		rawEndpoint: redactEndpoint(ParamRawString(cfg.Params, "url", "")),
		org:         ParamString(cfg.Params, "org", ""),
		bucket:      ParamString(cfg.Params, "bucket", ""),
		token:       ParamString(cfg.Params, "token", ""),
		measurement: measurement,
		keepDays:    keepDays,
		client:      &http.Client{Timeout: 12 * time.Second},
	}, nil
}

type influxDB2Backend struct {
	baseURL     string
	rawEndpoint string
	org         string
	bucket      string
	token       string
	measurement string
	keepDays    int
	client      *http.Client
}

func (b *influxDB2Backend) Endpoint() string     { return b.rawEndpoint }
func (b *influxDB2Backend) DatabaseName() string { return b.org + "/" + b.bucket }
func (b *influxDB2Backend) Close() error         { return nil }

type influxOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type influxRetentionRule struct {
	Type         string `json:"type"`
	EverySeconds int64  `json:"everySeconds"`
}

type influxBucket struct {
	ID             string                `json:"id"`
	OrgID          string                `json:"orgID"`
	Name           string                `json:"name"`
	RetentionRules []influxRetentionRule `json:"retentionRules"`
}

func (b *influxDB2Backend) TestConnection(ctx context.Context) TestReport {
	started := time.Now()
	report := TestReport{Steps: make([]TestStep, 0, 3)}

	// Step 1: /health connectivity & version
	s1 := time.Now()
	ver, healthErr := b.fetchHealth(ctx)
	l1 := time.Since(s1).Milliseconds()
	if healthErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "health", Label: "网络与服务健康检查", OK: false, LatencyMs: l1, Detail: healthErr.Error(),
		})
		report.Error = healthErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	report.Version = ver
	report.Steps = append(report.Steps, TestStep{
		Name: "health", Label: "网络与服务健康检查", OK: true, LatencyMs: l1, Detail: fmt.Sprintf("InfluxDB %s", ver),
	})

	// Step 2: Token auth & Organization lookup
	s2 := time.Now()
	orgObj, orgErr := b.findOrg(ctx)
	l2 := time.Since(s2).Milliseconds()
	if orgErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "auth", Label: "Token 鉴权与组织检查", OK: false, LatencyMs: l2, Detail: orgErr.Error(),
		})
		report.Error = orgErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	report.Steps = append(report.Steps, TestStep{
		Name: "auth", Label: "Token 鉴权与组织检查", OK: true, LatencyMs: l2, Detail: fmt.Sprintf("Org %s (%s)", orgObj.Name, orgObj.ID),
	})

	// Step 3: Bucket existence & retention
	s3 := time.Now()
	bucketObj, bucketErr := b.findBucket(ctx)
	l3 := time.Since(s3).Milliseconds()
	if bucketErr != nil {
		report.Steps = append(report.Steps, TestStep{
			Name: "bucket", Label: "Bucket 存储桶检查", OK: false, LatencyMs: l3, Detail: bucketErr.Error(),
		})
		report.Error = bucketErr.Error()
		report.LatencyMs = time.Since(started).Milliseconds()
		return report
	}
	detail := fmt.Sprintf("Bucket %s 尚未创建（可点击「初始化库表」自动创建）", b.bucket)
	if bucketObj != nil {
		days := bucketRetentionDays(bucketObj)
		if days > 0 {
			detail = fmt.Sprintf("Bucket %s 已就绪（留存 %d 天）", bucketObj.Name, days)
		} else {
			detail = fmt.Sprintf("Bucket %s 已就绪（永久保留）", bucketObj.Name)
		}
	}
	report.Steps = append(report.Steps, TestStep{
		Name: "bucket", Label: "Bucket 存储桶检查", OK: true, LatencyMs: l3, Detail: detail,
	})

	report.OK = true
	report.LatencyMs = time.Since(started).Milliseconds()
	return report
}

func (b *influxDB2Backend) InitSchema(ctx context.Context) error {
	existing, err := b.findBucket(ctx)
	if err != nil {
		return err
	}
	if existing != nil {
		return nil
	}
	orgObj, err := b.findOrg(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"orgID": orgObj.ID,
		"name":  b.bucket,
		"retentionRules": []influxRetentionRule{
			{Type: "expire", EverySeconds: int64(b.keepDays) * 86400},
		},
	}
	body, _ := json.Marshal(payload)
	_, err = b.doJSON(ctx, http.MethodPost, "/api/v2/buckets", body)
	return err
}

func (b *influxDB2Backend) WritePoints(ctx context.Context, points []Point) error {
	if len(points) == 0 {
		return nil
	}
	var buf strings.Builder
	meas := escapeInfluxMeasurement(b.measurement)
	for _, p := range points {
		tagID := p.TagID
		if tagID == "" {
			tagID = p.TagName
		}
		buf.WriteString(meas)
		buf.WriteString(",channel=")
		buf.WriteString(escapeInfluxTag(fallbackStr(p.Channel, "unknown")))
		buf.WriteString(",tag_id=")
		buf.WriteString(escapeInfluxTag(fallbackStr(tagID, "unknown")))
		buf.WriteString(",tag_name=")
		buf.WriteString(escapeInfluxTag(fallbackStr(p.TagName, tagID)))
		buf.WriteString(",data_type=")
		buf.WriteString(escapeInfluxTag(fallbackStr(p.DataType, "Float")))
		buf.WriteByte(' ')
		if p.DataType == "String" && p.StrVal != "" {
			buf.WriteString(`str_val="`)
			buf.WriteString(escapeInfluxFieldStr(p.StrVal))
			buf.WriteString(`",q=`)
			buf.WriteString(strconv.Itoa(p.Quality))
			buf.WriteByte('i')
		} else {
			buf.WriteString("val=")
			buf.WriteString(strconv.FormatFloat(p.Value, 'f', -1, 64))
			buf.WriteString(",q=")
			buf.WriteString(strconv.Itoa(p.Quality))
			buf.WriteByte('i')
			if p.StrVal != "" {
				buf.WriteString(`,str_val="`)
				buf.WriteString(escapeInfluxFieldStr(p.StrVal))
				buf.WriteByte('"')
			}
		}
		ts := p.Timestamp
		if ts <= 0 {
			ts = time.Now().UnixMilli()
		}
		buf.WriteByte(' ')
		buf.WriteString(strconv.FormatInt(ts, 10))
		buf.WriteByte('\n')
	}
	return b.writeLineProtocol(ctx, buf.String())
}

func (b *influxDB2Backend) WriteAlarms(ctx context.Context, events []AlarmEvent) error {
	if len(events) == 0 {
		return nil
	}
	var buf strings.Builder
	for _, ev := range events {
		buf.WriteString("fb_alarm_events,channel=")
		buf.WriteString(escapeInfluxTag(fallbackStr(ev.Channel, "unknown")))
		buf.WriteString(",tag_id=")
		buf.WriteString(escapeInfluxTag(fallbackStr(ev.TagID, "unknown")))
		buf.WriteString(",rule_id=")
		buf.WriteString(escapeInfluxTag(fallbackStr(ev.RuleID, "unknown")))
		buf.WriteString(",state=")
		buf.WriteString(escapeInfluxTag(fallbackStr(ev.State, "active")))
		buf.WriteString(",kind=")
		buf.WriteString(escapeInfluxTag(fallbackStr(ev.Kind, "high")))
		buf.WriteString(` event_id="`)
		buf.WriteString(escapeInfluxFieldStr(ev.ID))
		buf.WriteString(`",tag_name="`)
		buf.WriteString(escapeInfluxFieldStr(ev.TagName))
		buf.WriteString(`",threshold=`)
		buf.WriteString(strconv.FormatFloat(ev.Threshold, 'f', -1, 64))
		buf.WriteString(",val=")
		buf.WriteString(strconv.FormatFloat(ev.Value, 'f', -1, 64))
		buf.WriteString(`,message="`)
		buf.WriteString(escapeInfluxFieldStr(ev.Message))
		buf.WriteByte('"')
		ts := ev.Timestamp
		if ts <= 0 {
			ts = time.Now().UnixMilli()
		}
		buf.WriteByte(' ')
		buf.WriteString(strconv.FormatInt(ts, 10))
		buf.WriteByte('\n')
	}
	return b.writeLineProtocol(ctx, buf.String())
}

func (b *influxDB2Backend) WriteSnapshot(ctx context.Context, rec SnapshotRecord) error {
	if len(rec.Fields) == 0 {
		return nil
	}
	meas := escapeInfluxMeasurement(safeIdentifier(rec.Table))
	var buf strings.Builder
	buf.WriteString(meas)
	if rec.BatchID != "" {
		buf.WriteString(",batch_id=")
		buf.WriteString(escapeInfluxTag(rec.BatchID))
	}
	buf.WriteByte(' ')
	wrote := 0
	for _, f := range rec.Fields {
		lit, ok := influxFieldLiteral(f.Value)
		if !ok {
			continue
		}
		if wrote > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(escapeInfluxTag(safeIdentifier(f.Column)))
		buf.WriteByte('=')
		buf.WriteString(lit)
		wrote++
	}
	if wrote == 0 {
		return nil
	}
	ts := rec.Timestamp
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	buf.WriteByte(' ')
	buf.WriteString(strconv.FormatInt(ts, 10))
	buf.WriteByte('\n')
	return b.writeLineProtocol(ctx, buf.String())
}

func (b *influxDB2Backend) QueryHistory(ctx context.Context, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, error) {
	result := make(map[string][]HistoryPoint, len(tags))
	if len(tags) == 0 {
		return result, nil
	}
	for _, t := range tags {
		result[t.ID] = []HistoryPoint{}
	}

	tagFilterParts := make([]string, 0, len(tags))
	for _, t := range tags {
		id := t.ID
		if id == "" {
			id = t.Name
		}
		tagFilterParts = append(tagFilterParts, fmt.Sprintf(`r.tag_id == "%s"`, escapeFluxString(id)))
	}
	rangeClause := "range(start: -1h)"
	if startMs > 0 && endMs > 0 {
		rangeClause = fmt.Sprintf("range(start: %s, stop: %s)",
			time.UnixMilli(startMs).UTC().Format(time.RFC3339Nano),
			time.UnixMilli(endMs).UTC().Format(time.RFC3339Nano))
	} else if startMs > 0 {
		rangeClause = fmt.Sprintf("range(start: %s)", time.UnixMilli(startMs).UTC().Format(time.RFC3339Nano))
	}

	baseFlux := fmt.Sprintf(`base = from(bucket: "%s")
  |> %s
  |> filter(fn: (r) => r._measurement == "%s" and (%s))`,
		escapeFluxString(b.bucket), rangeClause, escapeFluxString(b.measurement), strings.Join(tagFilterParts, " or "))

	var flux string
	if intervalSec > 0 {
		// 单次往返返回 avg / min / max / count 四个聚合结果表
		flux = fmt.Sprintf(`%s
  |> filter(fn: (r) => r._field == "val")
base |> aggregateWindow(every: %ds, fn: mean, createEmpty: false) |> limit(n: %d) |> yield(name: "avg")
base |> aggregateWindow(every: %ds, fn: min, createEmpty: false) |> limit(n: %d) |> yield(name: "min")
base |> aggregateWindow(every: %ds, fn: max, createEmpty: false) |> limit(n: %d) |> yield(name: "max")
base |> aggregateWindow(every: %ds, fn: count, createEmpty: false) |> limit(n: %d) |> yield(name: "count")`,
			baseFlux, intervalSec, maxQueryPoints, intervalSec, maxQueryPoints, intervalSec, maxQueryPoints, intervalSec, maxQueryPoints)
	} else {
		flux = fmt.Sprintf(`%s
  |> filter(fn: (r) => r._field == "val" or r._field == "q" or r._field == "str_val")
  |> limit(n: %d)
  |> yield(name: "raw")`, baseFlux, maxQueryPoints)
	}

	rawCSV, err := b.queryFluxCSV(ctx, flux)
	if err != nil {
		return nil, err
	}
	rows, err := parseInfluxAnnotatedCSV(rawCSV)
	if err != nil {
		return nil, err
	}

	type bucketKey struct {
		tagID string
		ts    int64
	}
	merged := make(map[bucketKey]*HistoryPoint)
	for _, row := range rows {
		tagID := row["tag_id"]
		if tagID == "" {
			continue
		}
		ts, ok := parseFluxTimeMs(row["_time"])
		if !ok {
			continue
		}
		k := bucketKey{tagID: tagID, ts: ts}
		pt, exists := merged[k]
		if !exists {
			pt = &HistoryPoint{TS: ts, Count: 1}
			merged[k] = pt
		}
		resName := row["result"]
		field := row["_field"]
		valStr := row["_value"]
		switch {
		case intervalSec > 0 && resName == "min":
			if f, err := strconv.ParseFloat(valStr, 64); err == nil {
				pt.Min = f
			}
		case intervalSec > 0 && resName == "max":
			if f, err := strconv.ParseFloat(valStr, 64); err == nil {
				pt.Max = f
			}
		case intervalSec > 0 && resName == "count":
			if n, err := strconv.Atoi(valStr); err == nil && n > 0 {
				pt.Count = n
			}
		case field == "q":
			if qCode, err := strconv.Atoi(valStr); err == nil {
				pt.Quality = qualityName(qCode)
			}
		case field == "str_val":
			pt.StrVal = valStr
		default:
			if f, err := strconv.ParseFloat(valStr, 64); err == nil {
				pt.Value = f
				if pt.Min == 0 && pt.Max == 0 && intervalSec == 0 {
					pt.Min = f
					pt.Max = f
				}
			}
		}
	}

	for k, pt := range merged {
		if intervalSec > 0 && pt.Min == 0 && pt.Max == 0 && pt.Value != 0 {
			pt.Min, pt.Max = pt.Value, pt.Value
		}
		result[k.tagID] = append(result[k.tagID], *pt)
	}
	for tagID := range result {
		sort.Slice(result[tagID], func(i, j int) bool {
			return result[tagID][i].TS < result[tagID][j].TS
		})
	}
	return result, nil
}

func (b *influxDB2Backend) InspectSchema(ctx context.Context) (SchemaOverview, error) {
	overview := SchemaOverview{
		Database:      b.org + "/" + b.bucket,
		Engine:        "influxdb2",
		RetentionDays: b.keepDays,
		Tables:        []TableInfo{},
	}
	if ver, err := b.fetchHealth(ctx); err == nil {
		overview.Version = "InfluxDB " + ver
	}
	if bkt, err := b.findBucket(ctx); err == nil && bkt != nil {
		overview.RetentionDays = bucketRetentionDays(bkt)
	}
	flux := fmt.Sprintf(`import "influxdata/influxdb/schema"
schema.measurements(bucket: "%s")`, escapeFluxString(b.bucket))
	if rawCSV, err := b.queryFluxCSV(ctx, flux); err == nil {
		if rows, parseErr := parseInfluxAnnotatedCSV(rawCSV); parseErr == nil {
			for _, r := range rows {
				if name := strings.TrimSpace(r["_value"]); name != "" {
					extra := "存储规则快照 Measurement"
					if name == b.measurement {
						extra = "实时点位默认 Measurement"
					} else if name == "fb_alarm_events" {
						extra = "告警事件归档"
					}
					overview.Tables = append(overview.Tables, TableInfo{
						Name:  name,
						Kind:  "measurement",
						Extra: extra,
					})
				}
			}
		}
	}
	overview.TableCount = len(overview.Tables)
	return overview, nil
}

func (b *influxDB2Backend) ApplyRetention(ctx context.Context, policy RetentionConfig) error {
	if policy.KeepDays < 1 {
		return fmt.Errorf("keepDays must be >= 1")
	}
	bkt, err := b.findBucket(ctx)
	if err != nil {
		return err
	}
	if bkt == nil {
		return fmt.Errorf("bucket %q not found in org %q", b.bucket, b.org)
	}
	payload := map[string]any{
		"retentionRules": []influxRetentionRule{
			{Type: "expire", EverySeconds: int64(policy.KeepDays) * 86400},
		},
	}
	body, _ := json.Marshal(payload)
	if _, err := b.doJSON(ctx, http.MethodPatch, "/api/v2/buckets/"+url.PathEscape(bkt.ID), body); err != nil {
		return err
	}
	b.keepDays = policy.KeepDays
	return nil
}

func (b *influxDB2Backend) QueryReadOnly(ctx context.Context, query string, maxRows int) (*QueryResult, error) {
	clean, err := ValidateReadOnlyQuery("influxdb2", query)
	if err != nil {
		return nil, err
	}
	limit := ClampQueryMaxRows(maxRows)
	started := time.Now()
	rawCSV, err := b.queryFluxCSV(ctx, clean)
	if err != nil {
		return nil, err
	}
	cols, rows, truncated, err := parseInfluxTableResult(rawCSV, limit)
	if err != nil {
		return nil, err
	}
	return &QueryResult{
		Columns:    cols,
		Rows:       rows,
		RowCount:   len(rows),
		Truncated:  truncated,
		DurationMs: time.Since(started).Milliseconds(),
	}, nil
}

func parseInfluxTableResult(raw string, limit int) ([]string, [][]any, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}, [][]any{}, false, nil
	}
	r := csv.NewReader(strings.NewReader(trimmed))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var headers []string
	var keepIdx []int
	var keepCols []string
	rows := make([][]any, 0)
	truncated := false

	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, false, err
		}
		if len(rec) == 0 || (len(rec) == 1 && strings.TrimSpace(rec[0]) == "") {
			headers = nil
			continue
		}
		if strings.HasPrefix(rec[0], "#") {
			continue
		}
		if headers == nil {
			headers = rec
			if len(keepCols) == 0 {
				for i, col := range headers {
					if col == "" || col == "result" || col == "table" {
						continue
					}
					keepIdx = append(keepIdx, i)
					keepCols = append(keepCols, col)
				}
			}
			continue
		}
		if len(rows) >= limit {
			truncated = true
			continue
		}
		row := make([]any, 0, len(keepIdx))
		for _, idx := range keepIdx {
			if idx < len(rec) {
				row = append(row, rec[idx])
			} else {
				row = append(row, "")
			}
		}
		rows = append(rows, row)
	}
	if keepCols == nil {
		keepCols = []string{}
	}
	return keepCols, rows, truncated, nil
}

func (b *influxDB2Backend) fetchHealth(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL+"/health", nil)
	if err != nil {
		return "", err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("influxdb2 /health HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", err
	}
	if payload.Status != "" && !strings.EqualFold(payload.Status, "pass") {
		return "", fmt.Errorf("influxdb2 unhealthy: %s %s", payload.Status, payload.Message)
	}
	if payload.Version == "" {
		return "v2", nil
	}
	return payload.Version, nil
}

func (b *influxDB2Backend) findOrg(ctx context.Context) (*influxOrg, error) {
	raw, err := b.doJSON(ctx, http.MethodGet, "/api/v2/orgs?org="+url.QueryEscape(b.org), nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Orgs []influxOrg `json:"orgs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	for i := range payload.Orgs {
		if payload.Orgs[i].Name == b.org {
			return &payload.Orgs[i], nil
		}
	}
	return nil, fmt.Errorf("organization %q not found", b.org)
}

func (b *influxDB2Backend) findBucket(ctx context.Context) (*influxBucket, error) {
	path := fmt.Sprintf("/api/v2/buckets?org=%s&name=%s", url.QueryEscape(b.org), url.QueryEscape(b.bucket))
	raw, err := b.doJSON(ctx, http.MethodGet, path, nil)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, nil
		}
		return nil, err
	}
	var payload struct {
		Buckets []influxBucket `json:"buckets"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	for i := range payload.Buckets {
		if payload.Buckets[i].Name == b.bucket {
			return &payload.Buckets[i], nil
		}
	}
	return nil, nil
}

func (b *influxDB2Backend) writeLineProtocol(ctx context.Context, lines string) error {
	endpoint := fmt.Sprintf("%s/api/v2/write?org=%s&bucket=%s&precision=ms",
		b.baseURL, url.QueryEscape(b.org), url.QueryEscape(b.bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(lines))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+b.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(resp.Body)
	return formatInfluxHTTPError(resp.StatusCode, body)
}

func (b *influxDB2Backend) queryFluxCSV(ctx context.Context, flux string) (string, error) {
	endpoint := fmt.Sprintf("%s/api/v2/query?org=%s", b.baseURL, url.QueryEscape(b.org))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(flux))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Token "+b.token)
	req.Header.Set("Content-Type", "application/vnd.flux")
	req.Header.Set("Accept", "application/csv")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", formatInfluxHTTPError(resp.StatusCode, body)
	}
	return string(body), nil
}

func (b *influxDB2Backend) doJSON(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Token "+b.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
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
		return nil, formatInfluxHTTPError(resp.StatusCode, raw)
	}
	return raw, nil
}

func formatInfluxHTTPError(code int, body []byte) error {
	var errObj struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &errObj) == nil && errObj.Message != "" {
		return fmt.Errorf("influxdb2 HTTP %d (%s): %s", code, errObj.Code, errObj.Message)
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg != "" {
		return fmt.Errorf("influxdb2 HTTP %d: %s", code, msg)
	}
	return fmt.Errorf("influxdb2 HTTP %d", code)
}

func bucketRetentionDays(bkt *influxBucket) int {
	if bkt == nil {
		return 0
	}
	for _, r := range bkt.RetentionRules {
		if r.EverySeconds > 0 {
			return int(r.EverySeconds / 86400)
		}
	}
	return 0
}

func escapeInfluxMeasurement(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`, ` `, `\ `, "\n", "", "\r", "")
	return r.Replace(s)
}

func escapeInfluxTag(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `,`, `\,`, `=`, `\=`, ` `, `\ `, "\n", "", "\r", "")
	return r.Replace(s)
}

func escapeInfluxFieldStr(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", "")
	return r.Replace(s)
}

func escapeFluxString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ")
	return r.Replace(s)
}

func fallbackStr(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func influxFieldLiteral(value any) (string, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return "true", true
		}
		return "false", true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v) + "i", true
	case int64:
		return strconv.FormatInt(v, 10) + "i", true
	case string:
		return `"` + escapeInfluxFieldStr(v) + `"`, true
	default:
		return "", false
	}
}

func parseFluxTimeMs(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.UnixMilli(), true
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return ms, true
	}
	return 0, false
}

// parseInfluxAnnotatedCSV 解析 InfluxDB v2 Annotated CSV（支持多表空行分隔与 # 注释头）。
func parseInfluxAnnotatedCSV(raw string) ([]map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	r := csv.NewReader(strings.NewReader(trimmed))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	var headers []string
	var out []map[string]string
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) == 0 || (len(rec) == 1 && strings.TrimSpace(rec[0]) == "") {
			headers = nil
			continue
		}
		if strings.HasPrefix(rec[0], "#") {
			continue
		}
		if headers == nil {
			headers = rec
			continue
		}
		row := make(map[string]string, len(headers))
		for i, col := range headers {
			if col != "" && i < len(rec) {
				row[col] = rec[i]
			}
		}
		out = append(out, row)
	}
	return out, nil
}
