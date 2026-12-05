package acquisition

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const ProtocolHTTPREST = "HTTP / REST API"

// httpWebhookDrivers 保存当前正在运行的 webhook 模式通道，供 /api/ingest/http/{channelID} 投递。
var httpWebhookDrivers sync.Map // channelID -> *httpDriver

var (
	httpCursorMu    sync.RWMutex
	httpCursorStore RDBCursorStore
)

// SetHTTPCursorStore 注册全局 HTTP / REST 增量分页游标持久化存储（复用网关现有 SQLite kv 表）。
func SetHTTPCursorStore(store RDBCursorStore) {
	httpCursorMu.Lock()
	httpCursorStore = store
	httpCursorMu.Unlock()
}

func currentHTTPCursorStore() RDBCursorStore {
	httpCursorMu.RLock()
	defer httpCursorMu.RUnlock()
	return httpCursorStore
}

type httpConfig struct {
	Mode              string // poll | webhook
	Scheme            string // "" | http | https
	BaseURL           string
	Endpoint          string
	Method            string // GET | POST
	HeadersJSON       string
	RequestBody       string
	ResponseFormat    string // json | xml | regex
	AuthType          string // none | basic | bearer | api_key | login_token
	Username          string
	Password          string
	Token             string
	APIKey            string
	APIKeyIn          string // header | query
	APIKeyName        string
	LoginURL          string
	LoginMethod       string
	LoginBody         string
	LoginTokenPath    string
	TokenHeader       string
	TokenPrefix       string
	TokenTTLSec       int
	IngestToken       string
	TimestampPath     string
	StaleTimeoutSec   int
	TimeoutSec        int
	SSLMode           string
	TLSCAPath         string
	TLSServerName     string
	RecordsPath       string // Phase W2: JSON 数组路径（如 $.items），配置后按记录逐条发布
	CursorPath        string // Phase W2: 游标提取路径（支持顶层 $.nextCursor 或记录内 id）
	MaxPages          int    // Phase W2: 单轮最多翻页拉取页数 (1..10)
	WriteEnabled      bool   // Phase W2: 管理员授权受控反写开关（默认 false）
	WriteMethod       string // POST | PUT | PATCH
	WriteEndpoint     string
	WriteBodyTemplate string
}

func parseHTTPConfig(ch Channel) httpConfig {
	p := ch.Params
	cfg := httpConfig{
		Mode:              strings.ToLower(paramStr(p, "mode", "poll")),
		Scheme:            strings.ToLower(paramStr(p, "scheme", "")),
		BaseURL:           paramStr(p, "baseUrl", ""),
		Endpoint:          paramStr(p, "endpoint", "/"),
		Method:            strings.ToUpper(paramStr(p, "method", "GET")),
		HeadersJSON:       paramStr(p, "headersJson", ""),
		RequestBody:       paramStr(p, "requestBody", ""),
		ResponseFormat:    strings.ToLower(paramStr(p, "responseFormat", "json")),
		AuthType:          strings.ToLower(paramStr(p, "authType", "none")),
		Username:          paramStr(p, "username", ""),
		Password:          paramStr(p, "password", ""),
		Token:             paramStr(p, "token", ""),
		APIKey:            paramStr(p, "apiKey", ""),
		APIKeyIn:          strings.ToLower(paramStr(p, "apiKeyIn", "header")),
		APIKeyName:        paramStr(p, "apiKeyName", "X-API-Key"),
		LoginURL:          paramStr(p, "loginUrl", ""),
		LoginMethod:       strings.ToUpper(paramStr(p, "loginMethod", "POST")),
		LoginBody:         paramStr(p, "loginBody", ""),
		LoginTokenPath:    paramStr(p, "loginTokenPath", "$.token"),
		TokenHeader:       paramStr(p, "tokenHeader", "Authorization"),
		TokenPrefix:       paramStrRaw(p, "tokenPrefix", "Bearer "),
		TokenTTLSec:       paramInt(p, "tokenTtlSec", 3300),
		IngestToken:       paramStr(p, "ingestToken", ""),
		TimestampPath:     paramStr(p, "timestampPath", ""),
		StaleTimeoutSec:   paramInt(p, "staleTimeoutSec", 0),
		TimeoutSec:        paramInt(p, "timeoutSec", 5),
		SSLMode:           strings.ToLower(paramStr(p, "sslMode", "disable")),
		TLSCAPath:         paramStr(p, "tlsCaPath", ""),
		TLSServerName:     paramStr(p, "tlsServerName", ""),
		RecordsPath:       paramStr(p, "recordsPath", ""),
		CursorPath:        paramStr(p, "cursorPath", ""),
		MaxPages:          paramInt(p, "maxPages", 1),
		WriteEnabled:      paramBool(p, "writeEnabled", false),
		WriteMethod:       strings.ToUpper(paramStr(p, "writeMethod", "POST")),
		WriteEndpoint:     paramStr(p, "writeEndpoint", ""),
		WriteBodyTemplate: paramStr(p, "writeBodyTemplate", ""),
	}
	if cfg.Mode != "webhook" {
		cfg.Mode = "poll"
	}
	if cfg.Method != "POST" {
		cfg.Method = "GET"
	}
	if cfg.LoginMethod != "GET" {
		cfg.LoginMethod = "POST"
	}
	if cfg.TimeoutSec < 1 {
		cfg.TimeoutSec = 5
	}
	if cfg.TimeoutSec > 30 {
		cfg.TimeoutSec = 30
	}
	if cfg.TokenTTLSec < 30 {
		cfg.TokenTTLSec = 3300
	}
	if cfg.MaxPages < 1 {
		cfg.MaxPages = 1
	}
	if cfg.MaxPages > 10 {
		cfg.MaxPages = 10
	}
	return cfg
}

// paramStrRaw 保留尾部空格（如 "Bearer "）。
func paramStrRaw(p map[string]any, key, fallback string) string {
	if p == nil {
		return fallback
	}
	if s, ok := p[key].(string); ok {
		if s != "" {
			return s
		}
	}
	return fallback
}

type httpDriver struct {
	channel   Channel
	cfg       httpConfig
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)
	cursors   RDBCursorStore

	mu            sync.Mutex
	client        *http.Client
	cachedToken   string
	tokenExpireAt time.Time
	lastPushAt    time.Time
	cursor        string
	cursorLoaded  bool
	cancel        context.CancelFunc
	done          chan struct{}
}

func newHTTPDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	return &httpDriver{
		channel:   channel,
		cfg:       parseHTTPConfig(channel),
		tags:      append([]Tag(nil), tags...),
		publish:   publish,
		setStatus: setStatus,
		cursors:   currentHTTPCursorStore(),
	}
}

func (d *httpDriver) loadCursor(ctx context.Context) string {
	d.mu.Lock()
	if d.cursorLoaded {
		cur := d.cursor
		d.mu.Unlock()
		return cur
	}
	d.mu.Unlock()
	var val string
	if d.cursors != nil && d.channel.ID != "" {
		if stored, ok := d.cursors.GetCursor(ctx, d.channel.ID); ok {
			val = stored
		}
	}
	d.mu.Lock()
	d.cursor = val
	d.cursorLoaded = true
	d.mu.Unlock()
	return val
}

func (d *httpDriver) saveCursor(ctx context.Context, val string) {
	val = strings.TrimSpace(val)
	if val == "" {
		return
	}
	d.mu.Lock()
	d.cursor = val
	d.cursorLoaded = true
	d.mu.Unlock()
	if d.cursors != nil && d.channel.ID != "" {
		_ = d.cursors.SetCursor(ctx, d.channel.ID, val)
	}
}

func (d *httpDriver) ensureClient() (*http.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil {
		return d.client, nil
	}
	c, err := buildHTTPClient(d.cfg)
	if err != nil {
		return nil, err
	}
	d.client = c
	return c, nil
}

func (d *httpDriver) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()

	if d.cfg.Mode == "webhook" {
		httpWebhookDrivers.Store(d.channel.ID, d)
		d.setStatus(ChannelStatus{
			ID:     d.channel.ID,
			State:  "connecting",
			Detail: "Webhook 接收端点就绪，等待设备推送 (/api/ingest/http/" + d.channel.ID + ")",
		})
		go func() {
			defer close(d.done)
			defer httpWebhookDrivers.Delete(d.channel.ID)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					if d.cfg.StaleTimeoutSec <= 0 {
						continue
					}
					d.mu.Lock()
					last := d.lastPushAt
					d.mu.Unlock()
					if !last.IsZero() && time.Since(last) > time.Duration(d.cfg.StaleTimeoutSec)*time.Second {
						d.setStatus(ChannelStatus{
							ID:     d.channel.ID,
							State:  "offline",
							Detail: fmt.Sprintf("超过 %ds 未收到 Webhook 推送", d.cfg.StaleTimeoutSec),
						})
					}
				}
			}
		}()
		return nil
	}

	go func() {
		defer close(d.done)
		// HTTP 轮询周期下限 500ms，防高频请求压垮设备 Web 服务
		runPollLoop(runCtx, d.channel, 500*time.Millisecond, d.tags, d.Read, d.publish, d.setStatus)
	}()
	return nil
}

func (d *httpDriver) Stop(_ context.Context) error {
	d.mu.Lock()
	cancel := d.cancel
	done := d.done
	client := d.client
	d.client = nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if client != nil {
		client.CloseIdleConnections()
	}
	return nil
}

func (d *httpDriver) Write(ctx context.Context, tag Tag, val Value) error {
	if !d.cfg.WriteEnabled {
		return fmt.Errorf("HTTP / REST API 通道当前为只读采集模式（管理员可开启受控参数化反写模板）")
	}
	method, writeEp, writeBody, err := CompileHTTPWriteRequest(d.cfg.WriteMethod, d.cfg.WriteEndpoint, d.cfg.WriteBodyTemplate, tag, val, time.Now())
	if err != nil {
		return err
	}
	baseURL, err := buildHTTPBaseURL(d.channel, d.cfg)
	if err != nil {
		return err
	}
	targetURL, err := resolveHTTPEndpointURL(baseURL, writeEp)
	if err != nil {
		return err
	}
	client, err := d.ensureClient()
	if err != nil {
		return err
	}
	body, status, _, err := d.executeRequestOnce(ctx, client, method, targetURL, writeBody, true, false, fmt.Sprintf("HTTP WRITE (%s)", tag.Name))
	if err != nil {
		return fmt.Errorf("HTTP 受控反写失败: %w", err)
	}
	if d.cfg.AuthType == "login_token" && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		d.invalidateCachedToken()
		body, status, _, err = d.executeRequestOnce(ctx, client, method, targetURL, writeBody, true, true, fmt.Sprintf("HTTP WRITE (%s)", tag.Name))
		if err != nil {
			return fmt.Errorf("HTTP 受控反写重登后仍失败: %w", err)
		}
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("HTTP 受控反写返回非 2xx 状态码: HTTP %d (%s)", status, truncateSQLNote(string(body), 160))
	}
	return nil
}

func (d *httpDriver) Test(ctx context.Context, _ []Tag) error {
	if d.cfg.WriteEnabled {
		if err := ValidateHTTPWriteConfig(d.cfg.WriteMethod, d.cfg.WriteEndpoint, d.cfg.WriteBodyTemplate); err != nil {
			return err
		}
	}
	if d.cfg.Mode == "webhook" {
		if d.cfg.ResponseFormat != "json" && d.cfg.ResponseFormat != "xml" && d.cfg.ResponseFormat != "regex" {
			return fmt.Errorf("不支持的响应解析格式: %s", d.cfg.ResponseFormat)
		}
		return nil
	}
	res, err := ProbeHTTPChannel(ctx, d.channel, "")
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("目标接口返回非 2xx 状态码: HTTP %d", res.StatusCode)
	}
	return nil
}

// Read 在主动轮询模式下按端点合并分组请求，并支持 Phase W2 分页/增量游标数组流采集。
func (d *httpDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	if d.cfg.Mode == "webhook" || len(tags) == 0 {
		return nil, nil
	}
	type endpointGroup struct {
		endpoint string
		tags     []Tag
	}
	groupIndex := map[string]int{}
	var groups []endpointGroup
	for _, tag := range tags {
		override, _, _ := parseHTTPAddress(tag.Address, d.cfg.ResponseFormat)
		ep := d.cfg.Endpoint
		if override != "" {
			ep = override
		}
		if idx, exists := groupIndex[ep]; exists {
			groups[idx].tags = append(groups[idx].tags, tag)
		} else {
			groupIndex[ep] = len(groups)
			groups = append(groups, endpointGroup{endpoint: ep, tags: []Tag{tag}})
		}
	}

	out := make([]Sample, 0, len(tags))
	var firstErr error
	for _, g := range groups {
		isDefaultGroup := g.endpoint == d.cfg.Endpoint
		useCursor := isDefaultGroup && (d.cfg.CursorPath != "" || strings.Contains(g.endpoint, "{{cursor}}") || strings.Contains(d.cfg.RequestBody, "{{cursor}}"))
		maxPages := 1
		if useCursor && d.cfg.MaxPages > 1 {
			maxPages = d.cfg.MaxPages
		}
		cur := ""
		if useCursor {
			cur = d.loadCursor(ctx)
		}
		for page := 0; page < maxPages; page++ {
			ep := g.endpoint
			reqBody := d.cfg.RequestBody
			if useCursor {
				ep = renderHTTPCursorInEndpoint(ep, cur)
				reqBody = renderHTTPCursorInBody(reqBody, cur)
			}
			body, status, _, err := d.fetchEndpointWithBody(ctx, ep, reqBody, true)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				break
			}
			if status < 200 || status >= 300 {
				if firstErr == nil {
					firstErr = fmt.Errorf("HTTP %d (%s)", status, ep)
				}
				break
			}
			samples, nextCursor, rowCount := d.extractSamplesAndCursorFromBody(body, g.tags, isDefaultGroup)
			out = append(out, samples...)
			if !useCursor {
				break
			}
			if nextCursor != "" && nextCursor != cur {
				d.saveCursor(ctx, nextCursor)
				cur = nextCursor
				if rowCount == 0 {
					break
				}
			} else {
				break
			}
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (d *httpDriver) fetchEndpoint(ctx context.Context, endpoint string, recordFrames bool) ([]byte, int, string, error) {
	ep := renderHTTPCursorInEndpoint(endpoint, d.loadCursor(ctx))
	body := renderHTTPCursorInBody(d.cfg.RequestBody, d.loadCursor(ctx))
	return d.fetchEndpointWithBody(ctx, ep, body, recordFrames)
}

func (d *httpDriver) fetchEndpointWithBody(ctx context.Context, endpoint, reqBody string, recordFrames bool) ([]byte, int, string, error) {
	baseURL, err := buildHTTPBaseURL(d.channel, d.cfg)
	if err != nil {
		return nil, 0, "", err
	}
	targetURL, err := resolveHTTPEndpointURL(baseURL, endpoint)
	if err != nil {
		return nil, 0, "", err
	}
	client, err := d.ensureClient()
	if err != nil {
		return nil, 0, "", err
	}

	body, status, ct, err := d.executeRequestOnce(ctx, client, d.cfg.Method, targetURL, reqBody, recordFrames, false, "")
	if err != nil {
		return nil, 0, "", err
	}
	// login_token 模式下遇到 401/403 自动刷新 Token 并重试 1 次
	if d.cfg.AuthType == "login_token" && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		d.invalidateCachedToken()
		body, status, ct, err = d.executeRequestOnce(ctx, client, d.cfg.Method, targetURL, reqBody, recordFrames, true, "")
		if err != nil {
			return nil, 0, "", err
		}
	}
	return body, status, ct, nil
}

func (d *httpDriver) executeRequestOnce(ctx context.Context, client *http.Client, method, targetURL, rawBody string, recordFrames bool, forceRelogin bool, notePrefix string) ([]byte, int, string, error) {
	reqURL := targetURL
	var bodyReader io.Reader
	reqBody := ""
	if method != "GET" && rawBody != "" {
		reqBody = rawBody
		bodyReader = strings.NewReader(reqBody)
	}

	// API Key in query
	if d.cfg.AuthType == "api_key" && d.cfg.APIKeyIn == "query" {
		keyVal := ResolveRDBEnvValue(d.cfg.APIKey)
		if keyVal != "" && d.cfg.APIKeyName != "" {
			if parsed, err := url.Parse(reqURL); err == nil {
				q := parsed.Query()
				q.Set(d.cfg.APIKeyName, keyVal)
				parsed.RawQuery = q.Encode()
				reqURL = parsed.String()
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("User-Agent", "FactoryBridge-Edge/1.0")
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}

	// 应用用户自定义 Headers JSON
	if d.cfg.HeadersJSON != "" {
		var custom map[string]string
		if err := json.Unmarshal([]byte(d.cfg.HeadersJSON), &custom); err != nil {
			return nil, 0, "", fmt.Errorf("自定义请求头 headersJson 须为合法 JSON 对象: %w", err)
		}
		for k, v := range custom {
			if strings.TrimSpace(k) != "" {
				req.Header.Set(strings.TrimSpace(k), ResolveRDBEnvValue(v))
			}
		}
	}

	// 应用 5 种工业认证
	switch d.cfg.AuthType {
	case "basic":
		req.SetBasicAuth(d.cfg.Username, ResolveRDBEnvValue(d.cfg.Password))
	case "bearer":
		tok := ResolveRDBEnvValue(d.cfg.Token)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	case "api_key":
		if d.cfg.APIKeyIn != "query" {
			keyVal := ResolveRDBEnvValue(d.cfg.APIKey)
			if keyVal != "" && d.cfg.APIKeyName != "" {
				req.Header.Set(d.cfg.APIKeyName, keyVal)
			}
		}
	case "login_token":
		tok, err := d.acquireLoginToken(ctx, client, forceRelogin)
		if err != nil {
			return nil, 0, "", err
		}
		headerName := d.cfg.TokenHeader
		if headerName == "" {
			headerName = "Authorization"
		}
		req.Header.Set(headerName, d.cfg.TokenPrefix+tok)
	}

	started := time.Now()
	if recordFrames && d.channel.ID != "" {
		txLine := formatSanitizedHTTPRequest(method, reqURL, req.Header, reqBody)
		prefix := "HTTP"
		if notePrefix != "" {
			prefix = notePrefix
		}
		recordFrameWithNote(d.channel.ID, "TX", []byte(txLine), fmt.Sprintf("%s %s %s", prefix, method, redactURLForLog(reqURL)))
	}

	resp, err := client.Do(req)
	if err != nil {
		if recordFrames && d.channel.ID != "" {
			errMsg := "ERR: " + err.Error()
			recordFrameWithNote(d.channel.ID, "RX", []byte(errMsg), truncateSQLNote(errMsg, 180))
		}
		return nil, 0, "", err
	}
	defer resp.Body.Close()

	limited, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, resp.Header.Get("Content-Type"), err
	}
	if len(limited) > maxHTTPResponseBytes {
		return nil, resp.StatusCode, resp.Header.Get("Content-Type"), fmt.Errorf("HTTP 响应体超过 2MB 安全上限")
	}

	if recordFrames && d.channel.ID != "" {
		durMs := time.Since(started).Milliseconds()
		rxPrefix := "HTTP"
		if notePrefix != "" {
			rxPrefix = notePrefix + " OK"
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				rxPrefix = notePrefix + " ERR"
			}
		}
		note := fmt.Sprintf("%s %d %dB %dms", rxPrefix, resp.StatusCode, len(limited), durMs)
		preview := truncateSQLNote(string(limited), 320)
		if preview == "" {
			preview = note
		}
		recordFrameWithNote(d.channel.ID, "RX", []byte(preview), note)
	}
	return limited, resp.StatusCode, resp.Header.Get("Content-Type"), nil
}

func (d *httpDriver) invalidateCachedToken() {
	d.mu.Lock()
	d.cachedToken = ""
	d.tokenExpireAt = time.Time{}
	d.mu.Unlock()
}

func (d *httpDriver) acquireLoginToken(ctx context.Context, client *http.Client, force bool) (string, error) {
	if !force {
		d.mu.Lock()
		if d.cachedToken != "" && time.Now().Before(d.tokenExpireAt) {
			tok := d.cachedToken
			d.mu.Unlock()
			return tok, nil
		}
		d.mu.Unlock()
	}
	if d.cfg.LoginURL == "" {
		return "", fmt.Errorf("login_token 认证模式须配置登录接口地址 (loginUrl)")
	}
	baseURL, err := buildHTTPBaseURL(d.channel, d.cfg)
	if err != nil {
		return "", err
	}
	loginURL, err := resolveHTTPEndpointURL(baseURL, d.cfg.LoginURL)
	if err != nil {
		return "", err
	}
	pass := ResolveRDBEnvValue(d.cfg.Password)
	loginBody := d.cfg.LoginBody
	if loginBody == "" && d.cfg.LoginMethod == "POST" {
		b, _ := json.Marshal(map[string]string{"username": d.cfg.Username, "password": pass})
		loginBody = string(b)
	} else {
		loginBody = strings.ReplaceAll(loginBody, "{{username}}", d.cfg.Username)
		loginBody = strings.ReplaceAll(loginBody, "{{password}}", pass)
	}

	var reader io.Reader
	if d.cfg.LoginMethod == "POST" && loginBody != "" {
		reader = strings.NewReader(loginBody)
	}
	req, err := http.NewRequestWithContext(ctx, d.cfg.LoginMethod, loginURL, reader)
	if err != nil {
		return "", err
	}
	if d.cfg.LoginMethod == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("login_token 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("login_token 登录失败: HTTP %d", resp.StatusCode)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("login_token 响应不是合法 JSON: %w", err)
	}
	rawTok, found := extractJSONPath(doc, d.cfg.LoginTokenPath)
	if !found || rawTok == nil || strings.TrimSpace(fmt.Sprint(rawTok)) == "" {
		return "", fmt.Errorf("未能从登录响应路径 %q 提取到 Token", d.cfg.LoginTokenPath)
	}
	tok := strings.TrimSpace(fmt.Sprint(rawTok))

	d.mu.Lock()
	d.cachedToken = tok
	d.tokenExpireAt = time.Now().Add(time.Duration(d.cfg.TokenTTLSec) * time.Second)
	d.mu.Unlock()
	return tok, nil
}

func (d *httpDriver) extractSamplesAndCursorFromBody(body []byte, tags []Tag, allowRecordsCursor bool) ([]Sample, string, int) {
	if allowRecordsCursor && d.cfg.ResponseFormat == "json" && (d.cfg.RecordsPath != "" || d.cfg.CursorPath != "") {
		var doc any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&doc); err == nil {
			nextCursor := ""
			if d.cfg.CursorPath != "" {
				if rawCur, ok := extractJSONPath(doc, d.cfg.CursorPath); ok && rawCur != nil {
					nextCursor = formatScalarForFilter(rawCur)
				}
			}
			if d.cfg.RecordsPath != "" {
				if rawArr, ok := extractJSONPath(doc, d.cfg.RecordsPath); ok {
					if arr, isArr := rawArr.([]any); isArr {
						out := make([]Sample, 0, len(arr)*len(tags))
						nowMs := time.Now().UnixMilli()
						for _, elem := range arr {
							out = append(out, d.extractSamplesFromJSONDoc(elem, tags, nowMs)...)
							if nextCursor == "" && d.cfg.CursorPath != "" {
								if recCur, ok := extractJSONPath(elem, d.cfg.CursorPath); ok && recCur != nil {
									if s := formatScalarForFilter(recCur); s != "" {
										nextCursor = s
									}
								}
							}
						}
						// 若未配顶层 nextCursor 且单条记录内含游标字段，取最后一条记录的游标
						if d.cfg.CursorPath != "" && len(arr) > 0 {
							if _, topOK := extractJSONPath(doc, d.cfg.CursorPath); !topOK {
								if lastCur, ok := extractJSONPath(arr[len(arr)-1], d.cfg.CursorPath); ok && lastCur != nil {
									if s := formatScalarForFilter(lastCur); s != "" {
										nextCursor = s
									}
								}
							}
						}
						return out, nextCursor, len(arr)
					}
				}
				return nil, nextCursor, 0
			}
			samples := d.extractSamplesFromJSONDoc(doc, tags, time.Now().UnixMilli())
			return samples, nextCursor, 1
		}
	}
	return d.extractSamplesFromBody(body, tags), "", 1
}

func (d *httpDriver) extractSamplesFromJSONDoc(doc any, tags []Tag, nowMs int64) []Sample {
	sampleTS := nowMs
	baseQuality := QualityGood
	if d.cfg.TimestampPath != "" {
		if rawTS, okTS := extractJSONPath(doc, d.cfg.TimestampPath); okTS && rawTS != nil {
			if n, isNum := rawTS.(json.Number); isNum {
				if iv, err := n.Int64(); err == nil {
					rawTS = iv
				} else if fv, err := n.Float64(); err == nil {
					rawTS = fv
				}
			}
			if parsedMs, ok := parseRowTimestampMs(rawTS); ok {
				sampleTS = parsedMs
				if d.cfg.StaleTimeoutSec > 0 && nowMs-parsedMs > int64(d.cfg.StaleTimeoutSec)*1000 {
					baseQuality = QualityUncertain
				}
			}
		}
	}
	out := make([]Sample, 0, len(tags))
	for _, tag := range tags {
		_, _, expr := parseHTTPAddress(tag.Address, "json")
		if expr == "" {
			continue
		}
		rawVal, found := extractJSONPath(doc, expr)
		if !found || rawVal == nil {
			out = append(out, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: sampleTS, ReceivedAt: nowMs})
			continue
		}
		if num, ok := rawVal.(json.Number); ok {
			if fv, err := num.Float64(); err == nil {
				rawVal = fv
			} else {
				rawVal = num.String()
			}
		}
		val, ok := convertRDBValue(rawVal, tag)
		q := baseQuality
		if !ok {
			q = QualityBad
		}
		out = append(out, Sample{TagID: tag.ID, Value: val, Quality: q, SampledAt: sampleTS, ReceivedAt: nowMs})
	}
	return out
}

func (d *httpDriver) extractSamplesFromBody(body []byte, tags []Tag) []Sample {
	nowMs := time.Now().UnixMilli()
	var (
		jsonDoc    any
		jsonParsed bool
		jsonErr    error
	)
	ensureJSON := func() (any, error) {
		if !jsonParsed {
			jsonParsed = true
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			jsonErr = dec.Decode(&jsonDoc)
		}
		return jsonDoc, jsonErr
	}

	// 可选业务时间戳与陈旧数据判定
	sampleTS := nowMs
	baseQuality := QualityGood
	if d.cfg.TimestampPath != "" {
		var rawTS any
		var okTS bool
		if d.cfg.ResponseFormat == "xml" {
			rawTS, okTS = extractXMLPath(body, d.cfg.TimestampPath)
		} else if doc, err := ensureJSON(); err == nil {
			rawTS, okTS = extractJSONPath(doc, d.cfg.TimestampPath)
		}
		if okTS && rawTS != nil {
			if n, isNum := rawTS.(json.Number); isNum {
				if iv, err := n.Int64(); err == nil {
					rawTS = iv
				} else if fv, err := n.Float64(); err == nil {
					rawTS = fv
				}
			}
			if parsedMs, ok := parseRowTimestampMs(rawTS); ok {
				sampleTS = parsedMs
				if d.cfg.StaleTimeoutSec > 0 && nowMs-parsedMs > int64(d.cfg.StaleTimeoutSec)*1000 {
					baseQuality = QualityUncertain
				}
			}
		}
	}

	out := make([]Sample, 0, len(tags))
	for _, tag := range tags {
		_, fmtKind, expr := parseHTTPAddress(tag.Address, d.cfg.ResponseFormat)
		if expr == "" {
			continue
		}
		var (
			rawVal any
			found  bool
		)
		switch fmtKind {
		case "xml":
			rawVal, found = extractXMLPath(body, expr)
		case "regex":
			rawVal, found = extractRegexValue(body, expr)
		default:
			if doc, err := ensureJSON(); err == nil {
				rawVal, found = extractJSONPath(doc, expr)
			}
		}
		if !found || rawVal == nil {
			out = append(out, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: sampleTS, ReceivedAt: nowMs})
			continue
		}
		if num, ok := rawVal.(json.Number); ok {
			if fv, err := num.Float64(); err == nil {
				rawVal = fv
			} else {
				rawVal = num.String()
			}
		}
		val, ok := convertRDBValue(rawVal, tag)
		q := baseQuality
		if !ok {
			q = QualityBad
		}
		out = append(out, Sample{
			TagID:      tag.ID,
			Value:      val,
			Quality:    q,
			SampledAt:  sampleTS,
			ReceivedAt: nowMs,
		})
	}
	return out
}

// IngestHTTPWebhook 供 API 路由 /api/ingest/http/{channelID} 将设备主动推送的数据注入运行中的 Webhook 通道。
func IngestHTTPWebhook(_ context.Context, channelID, providedToken string, body []byte, contentType string) (int, int, error) {
	raw, ok := httpWebhookDrivers.Load(channelID)
	if !ok {
		return 0, http.StatusNotFound, fmt.Errorf("未找到运行中的 HTTP Webhook 通道 (%s)", channelID)
	}
	drv := raw.(*httpDriver)
	expected := ResolveRDBEnvValue(drv.cfg.IngestToken)
	if expected != "" {
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(providedToken)), []byte(expected)) != 1 {
			return 0, http.StatusUnauthorized, fmt.Errorf("Webhook Ingest Token 校验失败")
		}
	}
	if len(body) == 0 {
		return 0, http.StatusBadRequest, fmt.Errorf("推送报文体为空")
	}
	if len(body) > maxHTTPResponseBytes {
		return 0, http.StatusRequestEntityTooLarge, fmt.Errorf("推送报文超过 2MB 上限")
	}

	preview := truncateSQLNote(string(body), 320)
	note := fmt.Sprintf("WEBHOOK PUSH %dB (%s)", len(body), strings.TrimSpace(contentType))
	recordFrameWithNote(channelID, "RX", []byte(preview), note)

	samples := drv.extractSamplesFromBody(body, drv.tags)
	good := 0
	for _, s := range samples {
		drv.publish(s)
		if s.Quality != QualityBad {
			good++
		}
	}
	drv.mu.Lock()
	drv.lastPushAt = time.Now()
	drv.mu.Unlock()
	drv.setStatus(ChannelStatus{
		ID:     channelID,
		State:  "online",
		Detail: fmt.Sprintf("最近推送解析 %d/%d 点位", good, len(samples)),
	})
	return good, http.StatusOK, nil
}

// ProbeHTTPChannel 对指定 HTTP / REST API 通道发起一次只读试探请求并自动发现可采字段。
func ProbeHTTPChannel(ctx context.Context, ch Channel, overrideEndpoint string) (*HTTPProbeResult, error) {
	cfg := parseHTTPConfig(ch)
	if cfg.Mode == "webhook" && overrideEndpoint == "" && cfg.BaseURL == "" {
		return nil, fmt.Errorf("当前通道处于被动 Webhook 接收模式，无需主动试探外部接口（请将设备推送至 /api/ingest/http/%s）", ch.ID)
	}
	drv := &httpDriver{channel: ch, cfg: cfg}
	defer func() {
		if drv.client != nil {
			drv.client.CloseIdleConnections()
		}
	}()

	ep := cfg.Endpoint
	if strings.TrimSpace(overrideEndpoint) != "" {
		ep = strings.TrimSpace(overrideEndpoint)
	}
	baseURL, err := buildHTTPBaseURL(ch, cfg)
	if err != nil {
		return nil, err
	}
	resolvedURL, err := resolveHTTPEndpointURL(baseURL, ep)
	if err != nil {
		return nil, err
	}

	started := time.Now()
	body, status, ct, err := drv.fetchEndpoint(ctx, ep, false)
	if err != nil {
		return nil, err
	}
	durMs := time.Since(started).Milliseconds()

	rawText := string(body)
	if cfg.ResponseFormat == "json" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, body, "", "  "); err == nil {
			rawText = pretty.String()
		}
	}
	truncated := false
	const maxPreviewChars = 16384
	if len(rawText) > maxPreviewChars {
		rawText = rawText[:maxPreviewChars] + "\n... (truncated)"
		truncated = true
	}

	fields := DiscoverHTTPFields(body, cfg.ResponseFormat, 150)
	if fields == nil {
		fields = []HTTPProbeField{}
	}
	return &HTTPProbeResult{
		URL:            redactURLForLog(resolvedURL),
		Method:         cfg.Method,
		StatusCode:     status,
		DurationMs:     durMs,
		ContentType:    ct,
		ResponseFormat: cfg.ResponseFormat,
		RawPreview:     rawText,
		Truncated:      truncated,
		Fields:         fields,
	}, nil
}
