package acquisition

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	maxHTTPResponseBytes = 2 * 1024 * 1024 // 2 MB 响应体硬上限，防止边缘网关 OOM
	maxHTTPRedirects     = 3
)

var (
	cloudMetadataPrefix   = netip.MustParsePrefix("169.254.169.0/24")
	httpWritePlaceholder  = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	httpQuotedPlaceholder = regexp.MustCompile(`"\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}"`)
)

// ValidateHTTPTargetURL 校验目标设备 Web API URL：
// 1. 仅允许 http / https；
// 2. 允许工业局域网私网 IP 与回环测试地址，但硬拦截云厂商元数据地址（防 SSRF）。
func ValidateHTTPTargetURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("HTTP 目标 URL 不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("无效的 HTTP URL (%s): %w", trimmed, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("仅支持 http / https 协议（拒绝 %q）", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("HTTP URL 缺少主机名")
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "metadata.google.internal" || lowerHost == "metadata.goog" || lowerHost == "169.254.170.2" {
		return nil, fmt.Errorf("安全护栏已拦截：禁止访问云元数据地址 (%s)", host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if cloudMetadataPrefix.Contains(addr) || addr.String() == "169.254.170.2" || addr.String() == "fd00:ec2::254" {
			return nil, fmt.Errorf("安全护栏已拦截：禁止访问云元数据 IP (%s)", host)
		}
	}
	return u, nil
}

// buildHTTPBaseURL 根据通道 Host、Port 及可选 scheme / baseUrl 拼出标准基准 URL。
func buildHTTPBaseURL(ch Channel, cfg httpConfig) (string, error) {
	if cfg.BaseURL != "" {
		u, err := ValidateHTTPTargetURL(cfg.BaseURL)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(u.String(), "/"), nil
	}
	host := strings.TrimSpace(ch.Host)
	if host == "" {
		return "", fmt.Errorf("HTTP 通道主机地址 (host) 不能为空")
	}
	if strings.HasPrefix(strings.ToLower(host), "http://") || strings.HasPrefix(strings.ToLower(host), "https://") {
		u, err := ValidateHTTPTargetURL(host)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(u.String(), "/"), nil
	}
	scheme := cfg.Scheme
	if scheme == "" {
		if ch.Port == 443 || cfg.SSLMode == "require" || cfg.SSLMode == "verify-full" || cfg.SSLMode == "skip-verify" {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	port := ch.Port
	if port <= 0 {
		if scheme == "https" {
			port = 443
		} else {
			port = 80
		}
	}
	raw := fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, fmt.Sprintf("%d", port)))
	u, err := ValidateHTTPTargetURL(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// resolveHTTPEndpointURL 将基准 URL 与相对路径（或完整 URL）合并并通过 SSRF 校验。
func resolveHTTPEndpointURL(baseURL, endpoint string) (string, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		u, err := ValidateHTTPTargetURL(baseURL)
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}
	if strings.HasPrefix(strings.ToLower(ep), "http://") || strings.HasPrefix(strings.ToLower(ep), "https://") {
		u, err := ValidateHTTPTargetURL(ep)
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}
	base, err := ValidateHTTPTargetURL(baseURL)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(ep, "/") && !strings.HasPrefix(ep, "?") {
		ep = "/" + ep
	}
	rel, err := url.Parse(ep)
	if err != nil {
		return "", fmt.Errorf("无效的接口路径 (%s): %w", ep, err)
	}
	resolved := base.ResolveReference(rel)
	if _, err := ValidateHTTPTargetURL(resolved.String()); err != nil {
		return "", err
	}
	return resolved.String(), nil
}

// buildHTTPClient 构造受控 HTTP 客户端：支持自定义 CA TLS、连接池限制、防跨主机重定向泄露凭据。
func buildHTTPClient(cfg httpConfig) (*http.Client, error) {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	tlsCfg, err := buildRDBTLSConfig(cfg.SSLMode, cfg.TLSCAPath, cfg.TLSServerName)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		TLSClientConfig:       tlsCfg,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPRedirects {
				return fmt.Errorf("HTTP 重定向超过上限（%d 次）", maxHTTPRedirects)
			}
			if _, err := ValidateHTTPTargetURL(req.URL.String()); err != nil {
				return err
			}
			orig := via[0].URL
			if !strings.EqualFold(orig.Host, req.URL.Host) || !strings.EqualFold(orig.Scheme, req.URL.Scheme) {
				return fmt.Errorf("安全护栏已拦截跨主机重定向（%s -> %s），防止凭据泄露", orig.Host, req.URL.Host)
			}
			return nil
		},
	}, nil
}

func isSensitiveHTTPHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{"authorization", "cookie", "token", "api-key", "apikey", "secret", "password", "x-auth"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// formatSanitizedHTTPRequest 构造明文 HTTP 请求诊断报文，自动脱敏敏感请求头。
func formatSanitizedHTTPRequest(method, targetURL string, headers http.Header, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", method, redactURLForLog(targetURL))
	if len(headers) > 0 {
		keys := make([]string, 0, len(headers))
		for k := range headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			v := headers.Get(k)
			if isSensitiveHTTPHeader(k) {
				v = "***"
			}
			parts = append(parts, fmt.Sprintf("%s: %s", k, v))
		}
		fmt.Fprintf(&b, " | %s", strings.Join(parts, "; "))
	}
	if trimmed := strings.TrimSpace(body); trimmed != "" {
		fmt.Fprintf(&b, "\n%s", truncateSQLNote(trimmed, 240))
	}
	return b.String()
}

func redactURLForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = nil
	q := u.Query()
	changed := false
	for k := range q {
		if isSensitiveHTTPHeader(k) || strings.Contains(strings.ToLower(k), "key") {
			q.Set(k, "***")
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// ValidateHTTPWriteConfig 校验管理员授权的受控 HTTP 反写配置：
// 1. writeMethod 仅允许 POST / PUT / PATCH（拦截 DELETE 等破坏性方法）；
// 2. writeEndpoint 必填（不能含换行，若为完整 URL 则过 SSRF 校验）；
// 3. writeEndpoint 与 writeBodyTemplate 仅允许白名单占位符 {{value}}/{{tag}}/{{address}}/{{ts}}，且至少含 {{value}}；
// 4. 若提供 writeBodyTemplate，验证替换样本占位符后为合法 JSON（防止构造损坏或注入 JSON）。
func ValidateHTTPWriteConfig(method, endpoint, bodyTemplate string) error {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = "POST"
	}
	if m != "POST" && m != "PUT" && m != "PATCH" {
		return fmt.Errorf("受控 HTTP 反写仅允许 POST / PUT / PATCH 方法（禁止 %s）", m)
	}
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return fmt.Errorf("已启用 HTTP 受控反写但未配置反写接口路径 (writeEndpoint)")
	}
	if strings.ContainsAny(ep, "\r\n") {
		return fmt.Errorf("反写接口路径不可包含换行符")
	}
	lowerEp := strings.ToLower(ep)
	if strings.HasPrefix(lowerEp, "http://") || strings.HasPrefix(lowerEp, "https://") {
		probeEp := httpWritePlaceholder.ReplaceAllString(ep, "sample")
		if _, err := ValidateHTTPTargetURL(probeEp); err != nil {
			return err
		}
	}

	hasValue := false
	checkPlaceholders := func(src string) error {
		for _, match := range httpWritePlaceholder.FindAllStringSubmatch(src, -1) {
			key := strings.ToLower(match[1])
			switch key {
			case "value":
				hasValue = true
			case "tag", "address", "ts":
			default:
				return fmt.Errorf("HTTP 反写模板包含未授权占位符 {{%s}}（仅支持 {{value}} / {{tag}} / {{address}} / {{ts}}）", match[1])
			}
		}
		return nil
	}
	if err := checkPlaceholders(ep); err != nil {
		return err
	}
	body := strings.TrimSpace(bodyTemplate)
	if body != "" {
		if len(body) > maxRDBQueryLength {
			return fmt.Errorf("反写 JSON 请求体模板超过最大长度（%d 字符）", maxRDBQueryLength)
		}
		if err := checkPlaceholders(body); err != nil {
			return err
		}
		// 用样本 JSON 值渲染一次，确保模板本身为合法 JSON 结构
		rendered, err := renderHTTPWriteJSONBody(body, Tag{Name: "sample.tag", Address: "$.temp"}, NumberValue(1.5), time.Unix(1700000000, 0).UTC())
		if err != nil {
			return err
		}
		if !json.Valid([]byte(rendered)) {
			return fmt.Errorf("反写请求体模板 (writeBodyTemplate) 须为合法 JSON 结构")
		}
	}
	if !hasValue {
		return fmt.Errorf("HTTP 反写路径或请求体模板必须包含 {{value}} 占位符")
	}
	return nil
}

// CompileHTTPWriteRequest 编译受控 HTTP 反写请求的最终端点与安全 JSON 请求体（全部参数严格转义，防注入）。
func CompileHTTPWriteRequest(method, endpoint, bodyTemplate string, tag Tag, val Value, now time.Time) (string, string, string, error) {
	if err := ValidateHTTPWriteConfig(method, endpoint, bodyTemplate); err != nil {
		return "", "", "", err
	}
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = "POST"
	}
	rawVal, ok := extractRawRDBWriteValue(val)
	if !ok {
		return "", "", "", fmt.Errorf("写入值不能为空")
	}
	addrKey := extractHTTPWriteAddress(tag.Address)
	tsStr := now.UTC().Format(time.RFC3339)
	valStr := fmt.Sprint(rawVal)

	renderedEp := httpWritePlaceholder.ReplaceAllStringFunc(strings.TrimSpace(endpoint), func(match string) string {
		sub := httpWritePlaceholder.FindStringSubmatch(match)
		switch strings.ToLower(sub[1]) {
		case "value":
			return url.QueryEscape(valStr)
		case "tag":
			return url.QueryEscape(tag.Name)
		case "address":
			return url.QueryEscape(addrKey)
		case "ts":
			return url.QueryEscape(tsStr)
		default:
			return ""
		}
	})

	renderedBody := ""
	if trimmedBody := strings.TrimSpace(bodyTemplate); trimmedBody != "" {
		var err error
		renderedBody, err = renderHTTPWriteJSONBody(trimmedBody, tag, val, now)
		if err != nil {
			return "", "", "", err
		}
	}
	return m, renderedEp, renderedBody, nil
}

func renderHTTPWriteJSONBody(tpl string, tag Tag, val Value, now time.Time) (string, error) {
	rawVal, ok := extractRawRDBWriteValue(val)
	if !ok {
		return "", fmt.Errorf("写入值不能为空")
	}
	addrKey := extractHTTPWriteAddress(tag.Address)
	tsStr := now.UTC().Format(time.RFC3339)

	// 先处理带引号的 "{{placeholder}}"（始终安全序列化为 JSON 字符串，防止字符串值注入破坏引号）
	pass1 := httpQuotedPlaceholder.ReplaceAllStringFunc(tpl, func(match string) string {
		sub := httpQuotedPlaceholder.FindStringSubmatch(match)
		var str string
		switch strings.ToLower(sub[1]) {
		case "value":
			str = fmt.Sprint(rawVal)
		case "tag":
			str = tag.Name
		case "address":
			str = addrKey
		case "ts":
			str = tsStr
		}
		encoded, _ := json.Marshal(str)
		return string(encoded)
	})
	// 再处理裸 {{placeholder}}（按原生 JSON 类型输出数字/布尔/字符串）
	pass2 := httpWritePlaceholder.ReplaceAllStringFunc(pass1, func(match string) string {
		sub := httpWritePlaceholder.FindStringSubmatch(match)
		var v any
		switch strings.ToLower(sub[1]) {
		case "value":
			v = rawVal
		case "tag":
			v = tag.Name
		case "address":
			v = addrKey
		case "ts":
			v = tsStr
		}
		encoded, _ := json.Marshal(v)
		return string(encoded)
	})
	return pass2, nil
}

func extractHTTPWriteAddress(addr string) string {
	_, _, expr := parseHTTPAddress(addr, "json")
	s := strings.TrimSpace(expr)
	s = strings.TrimPrefix(s, "$.")
	s = strings.TrimPrefix(s, "$")
	return strings.TrimSpace(s)
}

func renderHTTPCursorInEndpoint(endpoint, cursor string) string {
	if !strings.Contains(endpoint, "{{cursor}}") {
		return endpoint
	}
	return strings.ReplaceAll(endpoint, "{{cursor}}", url.QueryEscape(cursor))
}

func renderHTTPCursorInBody(body, cursor string) string {
	if !strings.Contains(body, "{{cursor}}") {
		return body
	}
	encoded, _ := json.Marshal(cursor)
	out := strings.ReplaceAll(body, `"{{cursor}}"`, string(encoded))
	return strings.ReplaceAll(out, "{{cursor}}", string(encoded))
}
