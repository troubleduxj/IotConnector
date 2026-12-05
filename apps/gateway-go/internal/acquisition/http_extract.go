package acquisition

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// HTTPProbeField 描述试探接口响应后自动发现的一个可采字段。
type HTTPProbeField struct {
	Path              string `json:"path"`
	SuggestedAddress  string `json:"suggestedAddress"`
	SuggestedDataType string `json:"suggestedDataType"`
	SampleValue       string `json:"sampleValue"`
}

// HTTPProbeResult 为 /api/channels/{id}/http/probe 试探结果。
type HTTPProbeResult struct {
	URL            string           `json:"url"`
	Method         string           `json:"method"`
	StatusCode     int              `json:"statusCode"`
	DurationMs     int64            `json:"durationMs"`
	ContentType    string           `json:"contentType"`
	ResponseFormat string           `json:"responseFormat"`
	RawPreview     string           `json:"rawPreview"`
	Truncated      bool             `json:"truncated,omitempty"`
	Fields         []HTTPProbeField `json:"fields"`
}

// parseHTTPAddress 解析 HTTP / REST 位号地址：
// 支持：
//   - $.data.temperature / data.temperature / $.items[code=T1].val
//   - /api/v2/power#$.voltage（多端点覆盖，同轮按端点合并请求）
//   - xml:DeviceStatus/Temperature（或 /api/xml#xml:DeviceStatus/Temperature）
//   - regex:cpu_temp\s+([0-9.]+)（或 /metrics#regex:cpu_temp\s+([0-9.]+)）
func parseHTTPAddress(addr, defaultFormat string) (endpointOverride, format, expr string) {
	trimmed := strings.TrimSpace(addr)
	format = strings.ToLower(strings.TrimSpace(defaultFormat))
	if format == "" {
		format = "json"
	}
	if trimmed == "" {
		return "", format, ""
	}
	// 检查是否带端点覆盖前缀：/path#expr 或 http(s)://...#expr
	if idx := strings.IndexByte(trimmed, '#'); idx > 0 {
		prefix := strings.TrimSpace(trimmed[:idx])
		lowerPrefix := strings.ToLower(prefix)
		if strings.HasPrefix(prefix, "/") || strings.HasPrefix(lowerPrefix, "http://") || strings.HasPrefix(lowerPrefix, "https://") {
			endpointOverride = prefix
			trimmed = strings.TrimSpace(trimmed[idx+1:])
		}
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "xml:"):
		return endpointOverride, "xml", strings.TrimSpace(trimmed[4:])
	case strings.HasPrefix(lower, "regex:"):
		return endpointOverride, "regex", strings.TrimSpace(trimmed[6:])
	case strings.HasPrefix(lower, "json:"):
		return endpointOverride, "json", strings.TrimSpace(trimmed[5:])
	default:
		return endpointOverride, format, trimmed
	}
}

type jsonPathStep struct {
	field       string
	hasIndex    bool
	index       int
	filterKey   string
	filterValue string
}

// parseJSONPathSteps 解析简化工业 JSONPath：$.a.b[0].c、items[code=T1].val、data.temp。
func parseJSONPathSteps(expr string) ([]jsonPathStep, error) {
	s := strings.TrimSpace(expr)
	if s == "" || s == "$" || s == "." {
		return nil, nil
	}
	if strings.HasPrefix(s, "$.") {
		s = s[2:]
	} else if strings.HasPrefix(s, "$") {
		s = s[1:]
	}
	s = strings.TrimPrefix(s, ".")
	if s == "" {
		return nil, nil
	}

	var steps []jsonPathStep
	i := 0
	n := len(s)
	for i < n {
		if s[i] == '.' {
			i++
			continue
		}
		if s[i] == '[' {
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				return nil, fmt.Errorf("JSONPath 缺少闭合中括号: %s", expr)
			}
			inner := strings.TrimSpace(s[i+1 : i+1+end])
			step, err := parseBracketStep(inner)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			i += end + 2
			continue
		}
		start := i
		for i < n && s[i] != '.' && s[i] != '[' {
			i++
		}
		seg := strings.TrimSpace(s[start:i])
		if seg != "" {
			steps = append(steps, jsonPathStep{field: seg})
		}
	}
	return steps, nil
}

func parseBracketStep(inner string) (jsonPathStep, error) {
	if inner == "" {
		return jsonPathStep{}, fmt.Errorf("空数组索引 []")
	}
	// 条件筛选 [key=value] 或 [?(@.key=='value')]
	trimmed := strings.TrimPrefix(inner, "?")
	trimmed = strings.TrimSpace(trimmed)
	if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if eqIdx := strings.IndexByte(trimmed, '='); eqIdx > 0 {
		lhs := strings.TrimSpace(trimmed[:eqIdx])
		lhs = strings.TrimPrefix(lhs, "@.")
		rhs := strings.TrimSpace(trimmed[eqIdx+1:])
		rhs = strings.TrimPrefix(rhs, "=") // 兼容 ==
		rhs = strings.TrimSpace(rhs)
		rhs = strings.Trim(rhs, `"'`)
		if lhs == "" {
			return jsonPathStep{}, fmt.Errorf("无效数组筛选条件: [%s]", inner)
		}
		return jsonPathStep{filterKey: lhs, filterValue: rhs}, nil
	}
	// 引号键名 ['a.b']
	if (strings.HasPrefix(inner, "'") && strings.HasSuffix(inner, "'")) ||
		(strings.HasPrefix(inner, `"`) && strings.HasSuffix(inner, `"`)) {
		return jsonPathStep{field: inner[1 : len(inner)-1]}, nil
	}
	// 整数下标 [0]
	idx, err := strconv.Atoi(inner)
	if err != nil || idx < 0 {
		return jsonPathStep{}, fmt.Errorf("无效数组下标 [%s]", inner)
	}
	return jsonPathStep{hasIndex: true, index: idx}, nil
}

// extractJSONPath 从已解析的 JSON 文档中按路径取值（支持嵌套对象、数组下标与 [key=val] 筛选）。
func extractJSONPath(doc any, expr string) (any, bool) {
	steps, err := parseJSONPathSteps(expr)
	if err != nil {
		return nil, false
	}
	cur := doc
	for _, step := range steps {
		switch {
		case step.filterKey != "":
			arr, ok := cur.([]any)
			if !ok {
				return nil, false
			}
			matched := false
			for _, elem := range arr {
				obj, ok := elem.(map[string]any)
				if !ok {
					continue
				}
				v, found := lookupMapCI(obj, step.filterKey)
				if found && formatScalarForFilter(v) == step.filterValue {
					cur = obj
					matched = true
					break
				}
			}
			if !matched {
				return nil, false
			}
		case step.hasIndex:
			arr, ok := cur.([]any)
			if !ok || step.index < 0 || step.index >= len(arr) {
				return nil, false
			}
			cur = arr[step.index]
		default:
			obj, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			v, found := lookupMapCI(obj, step.field)
			if !found {
				return nil, false
			}
			cur = v
		}
	}
	return cur, true
}

func lookupMapCI(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return nil, false
}

func formatScalarForFilter(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case float64:
		if math.Trunc(t) == t {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

// extractXMLPath 按简化路径（如 DeviceStatus/Temperature 或 DeviceStatus/Sensor@value）提取 XML 文本或属性值。
func extractXMLPath(body []byte, path string) (string, bool) {
	clean := strings.Trim(strings.TrimSpace(path), "/")
	if clean == "" {
		return "", false
	}
	attrName := ""
	if at := strings.IndexByte(clean, '@'); at >= 0 {
		attrName = strings.TrimSpace(clean[at+1:])
		clean = strings.Trim(strings.TrimSpace(clean[:at]), "/")
	}
	wantParts := strings.Split(clean, "/")
	dec := xml.NewDecoder(bytes.NewReader(body))
	var stack []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			if matchXMLStack(stack, wantParts) {
				if attrName != "" {
					for _, a := range t.Attr {
						if strings.EqualFold(a.Name.Local, attrName) {
							return strings.TrimSpace(a.Value), true
						}
					}
					return "", false
				}
				// 读取当前节点文本内容
				var text strings.Builder
				depth := 1
				for depth > 0 {
					inner, err := dec.Token()
					if err != nil {
						return "", false
					}
					switch it := inner.(type) {
					case xml.StartElement:
						depth++
					case xml.EndElement:
						depth--
					case xml.CharData:
						if depth == 1 {
							text.Write(it)
						}
					}
				}
				return strings.TrimSpace(text.String()), true
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
}

func matchXMLStack(stack, want []string) bool {
	if len(stack) < len(want) {
		return false
	}
	// 允许从根完整匹配，也允许省略最外层根元素匹配后缀
	offset := len(stack) - len(want)
	for i := range want {
		if !strings.EqualFold(stack[offset+i], want[i]) {
			return false
		}
	}
	return true
}

// extractRegexValue 使用正则表达式提取文本响应中的第 1 个捕获组（无捕获组时取完整匹配）。
func extractRegexValue(body []byte, pattern string) (string, bool) {
	p := strings.TrimSpace(pattern)
	if p == "" || len(p) > 512 {
		return "", false
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return "", false
	}
	m := re.FindSubmatch(body)
	if len(m) == 0 {
		return "", false
	}
	if len(m) >= 2 {
		return strings.TrimSpace(string(m[1])), true
	}
	return strings.TrimSpace(string(m[0])), true
}

// DiscoverHTTPFields 自动递归发现接口响应中的所有可采集叶子字段，供控制台一键批量导入位号。
func DiscoverHTTPFields(body []byte, format string, maxFields int) []HTTPProbeField {
	if maxFields <= 0 {
		maxFields = 150
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "xml":
		return discoverXMLFields(body, maxFields)
	case "regex", "text":
		return nil
	default:
		var doc any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil
		}
		var out []HTTPProbeField
		flattenJSONFields("$", doc, 0, maxFields, &out)
		return out
	}
}

var arrayItemKeyCandidates = []string{"code", "tag", "name", "key", "id", "sensor", "channel"}

func pickArrayFilterKey(items []any) string {
	if len(items) == 0 {
		return ""
	}
	for _, cand := range arrayItemKeyCandidates {
		seen := map[string]bool{}
		valid := true
		for _, item := range items {
			obj, ok := item.(map[string]any)
			if !ok {
				valid = false
				break
			}
			raw, exists := obj[cand]
			if !exists || raw == nil {
				valid = false
				break
			}
			// 仅用短标量（字符串/整数）作为筛选键
			switch raw.(type) {
			case map[string]any, []any:
				valid = false
			}
			if !valid {
				break
			}
			s := formatScalarForFilter(raw)
			if s == "" || len(s) > 40 || strings.ContainsAny(s, "[]=#\r\n") || seen[s] {
				valid = false
				break
			}
			seen[s] = true
		}
		if valid && len(seen) == len(items) {
			return cand
		}
	}
	return ""
}

func flattenJSONFields(prefix string, val any, depth, maxFields int, out *[]HTTPProbeField) {
	if len(*out) >= maxFields || depth > 8 {
		return
	}
	switch typed := val.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for k := range typed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if len(*out) >= maxFields {
				return
			}
			nextPath := prefix + "." + k
			if strings.ContainsAny(k, ".[] ") {
				nextPath = fmt.Sprintf("%s['%s']", prefix, k)
			}
			flattenJSONFields(nextPath, typed[k], depth+1, maxFields, out)
		}
	case []any:
		limit := len(typed)
		if limit > 20 {
			limit = 20
		}
		filterKey := pickArrayFilterKey(typed[:limit])
		for i := 0; i < limit && len(*out) < maxFields; i++ {
			if filterKey != "" {
				obj := typed[i].(map[string]any)
				kv := formatScalarForFilter(obj[filterKey])
				nextPrefix := fmt.Sprintf("%s[%s=%s]", prefix, filterKey, kv)
				// 遍历该元素除 filterKey 外的字段（如果只有 1 个字段则保留）
				keys := make([]string, 0, len(obj))
				for k := range obj {
					if k == filterKey && len(obj) > 1 {
						continue
					}
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if len(*out) >= maxFields {
						return
					}
					flattenJSONFields(nextPrefix+"."+k, obj[k], depth+1, maxFields, out)
				}
			} else {
				flattenJSONFields(fmt.Sprintf("%s[%d]", prefix, i), typed[i], depth+1, maxFields, out)
			}
		}
	case nil:
		return
	default:
		dt, sampleStr := inferJSONFieldType(typed)
		*out = append(*out, HTTPProbeField{
			Path:              prefix,
			SuggestedAddress:  prefix,
			SuggestedDataType: dt,
			SampleValue:       sampleStr,
		})
	}
}

func inferJSONFieldType(v any) (string, string) {
	switch t := v.(type) {
	case bool:
		return "Bool", strconv.FormatBool(t)
	case json.Number:
		s := t.String()
		if !strings.ContainsAny(s, ".eE") {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= math.MinInt32 && n <= math.MaxInt32 {
				return "Int32", s
			}
		}
		return "Float", s
	case float64:
		if math.Trunc(t) == t && t >= math.MinInt32 && t <= math.MaxInt32 {
			return "Int32", strconv.FormatInt(int64(t), 10)
		}
		return "Float", strconv.FormatFloat(t, 'f', -1, 64)
	default:
		s := strings.TrimSpace(fmt.Sprint(t))
		return "String", truncateSQLNote(s, 80)
	}
}

func discoverXMLFields(body []byte, maxFields int) []HTTPProbeField {
	dec := xml.NewDecoder(bytes.NewReader(body))
	var stack []string
	var textBuf []strings.Builder
	seen := map[string]bool{}
	var out []HTTPProbeField
	for len(out) < maxFields {
		tok, err := dec.Token()
		if err == io.EOF || err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			textBuf = append(textBuf, strings.Builder{})
		case xml.CharData:
			if len(textBuf) > 0 {
				textBuf[len(textBuf)-1].Write(t)
			}
		case xml.EndElement:
			if len(stack) > 0 {
				txt := strings.TrimSpace(textBuf[len(textBuf)-1].String())
				if txt != "" {
					p := strings.Join(stack, "/")
					if !seen[p] {
						seen[p] = true
						dt := inferTextDataType(txt)
						out = append(out, HTTPProbeField{
							Path:              p,
							SuggestedAddress:  "xml:" + p,
							SuggestedDataType: dt,
							SampleValue:       truncateSQLNote(txt, 80),
						})
					}
				}
				stack = stack[:len(stack)-1]
				textBuf = textBuf[:len(textBuf)-1]
			}
		}
	}
	return out
}

func inferTextDataType(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "true" || lower == "false" {
		return "Bool"
	}
	if _, err := strconv.ParseInt(lower, 10, 32); err == nil {
		return "Int32"
	}
	if _, err := strconv.ParseFloat(lower, 64); err == nil {
		return "Float"
	}
	return "String"
}
