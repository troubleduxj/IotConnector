package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

const maxWebhookIngestBodyBytes = 2*1024*1024 + 1

type sqliteHTTPCursorStore struct {
	db *db.DB
}

func httpCursorKey(channelID string) string { return "http_cursor:" + channelID }

func (c *sqliteHTTPCursorStore) GetCursor(ctx context.Context, channelID string) (string, bool) {
	if c == nil || c.db == nil || channelID == "" {
		return "", false
	}
	var val string
	if err := c.db.RO().QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, httpCursorKey(channelID)).Scan(&val); err != nil {
		return "", false
	}
	return val, true
}

func (c *sqliteHTTPCursorStore) SetCursor(ctx context.Context, channelID, value string) error {
	if c == nil || c.db == nil || channelID == "" {
		return nil
	}
	_, err := c.db.ExecContext(ctx,
		`INSERT INTO kv(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		httpCursorKey(channelID), value)
	return err
}

func (c *sqliteHTTPCursorStore) DeleteCursor(ctx context.Context, channelID string) error {
	if c == nil || c.db == nil || channelID == "" {
		return nil
	}
	_, err := c.db.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, httpCursorKey(channelID))
	return err
}

// validateHTTPChannelWritePolicy 强制实施 Phase W2 受控 HTTP 反写策略：
// 1. 非管理员禁止开启或修改 HTTP / REST API 反写开关、方法、路径与 JSON 模板（403）；
// 2. 开启反写时在保存期必须通过 ValidateHTTPWriteConfig 安全校验（400）。
func validateHTTPChannelWritePolicy(r *http.Request, protocol string, prevParams, nextParams map[string]any) (int, string) {
	if protocol != acquisition.ProtocolHTTPREST {
		return 0, ""
	}
	prevEnabled := rdbWriteParamBool(prevParams, "writeEnabled")
	nextEnabled := rdbWriteParamBool(nextParams, "writeEnabled")
	prevMethod := strings.ToUpper(strings.TrimSpace(stringValue(prevParams["writeMethod"])))
	nextMethod := strings.ToUpper(strings.TrimSpace(stringValue(nextParams["writeMethod"])))
	prevEp := strings.TrimSpace(stringValue(prevParams["writeEndpoint"]))
	nextEp := strings.TrimSpace(stringValue(nextParams["writeEndpoint"]))
	prevTpl := strings.TrimSpace(stringValue(prevParams["writeBodyTemplate"]))
	nextTpl := strings.TrimSpace(stringValue(nextParams["writeBodyTemplate"]))

	changed := prevEnabled != nextEnabled || prevMethod != nextMethod || prevEp != nextEp || prevTpl != nextTpl
	if changed && (nextEnabled || prevEnabled || nextEp != "" || nextTpl != "") {
		if !auth.RoleAtLeast(principal(r).Role, RoleAdmin) {
			return http.StatusForbidden, "只有管理员可启用或修改 HTTP / REST API 受控反写配置"
		}
	}
	if nextEnabled {
		if err := acquisition.ValidateHTTPWriteConfig(nextMethod, nextEp, nextTpl); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	}
	return 0, ""
}

func (s *Server) probeChannelHTTP(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	cfg := s.cfg()
	var target *acquisition.Channel
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			copiedParams := make(map[string]any, len(ch.Params))
			for k, v := range ch.Params {
				copiedParams[k] = v
			}
			c := acquisition.Channel{
				ID:             ch.ID,
				Protocol:       ch.Protocol,
				Host:           ch.Host,
				Port:           ch.Port,
				Enabled:        ch.Enabled,
				PollIntervalMs: ch.PollIntervalMs,
				Params:         copiedParams,
			}
			target = &c
			break
		}
	}
	if target == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}
	if target.Protocol != acquisition.ProtocolHTTPREST {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not HTTP / REST API"})
		return
	}

	var body struct {
		Endpoint string         `json:"endpoint"`
		Host     string         `json:"host"`
		Port     int            `json:"port"`
		Params   map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if strings.TrimSpace(body.Host) != "" {
		target.Host = strings.TrimSpace(body.Host)
	}
	if body.Port > 0 && body.Port <= 65535 {
		target.Port = body.Port
	}
	if body.Params != nil {
		preserveSecrets(body.Params)
		for k, v := range body.Params {
			target.Params[k] = v
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, err := acquisition.ProbeHTTPChannel(ctx, *target, body.Endpoint)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

// ingestChannelHTTP 接收被动推送（Webhook）模式设备主动 POST 上报的数据。
// 鉴权由通道独立配置的 ingestToken 负责（Authorization: Bearer / X-API-Key / X-Ingest-Token / ?token=），与管理会话隔离。
func (s *Server) ingestChannelHTTP(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	if channelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channelID required"})
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookIngestBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	token := extractWebhookIngestToken(r)
	accepted, status, err := acquisition.IngestHTTPWebhook(r.Context(), channelID, token, rawBody, r.Header.Get("Content-Type"))
	if err != nil {
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"channelId":    channelID,
		"acceptedTags": accepted,
	})
}

func extractWebhookIngestToken(r *http.Request) string {
	if tok := bearerToken(r); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Ingest-Token")); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(r.Header.Get("X-API-Key")); tok != "" {
		return tok
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func (s *Server) getChannelHTTPCursor(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	cfg := s.cfg()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			if ch.Protocol != acquisition.ProtocolHTTPREST {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not HTTP / REST API"})
				return
			}
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}
	cursor := ""
	hasCursor := false
	if s.state != nil && s.state.db != nil {
		store := &sqliteHTTPCursorStore{db: s.state.db}
		cursor, hasCursor = store.GetCursor(r.Context(), channelID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cursor": cursor, "hasCursor": hasCursor})
}

func (s *Server) resetChannelHTTPCursor(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	cfg := s.cfg()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			if ch.Protocol != acquisition.ProtocolHTTPREST {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not HTTP / REST API"})
				return
			}
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}
	var body struct {
		Cursor string `json:"cursor"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	target := strings.TrimSpace(body.Cursor)
	if s.state != nil && s.state.db != nil {
		store := &sqliteHTTPCursorStore{db: s.state.db}
		if target != "" {
			if err := store.SetCursor(r.Context(), channelID, target); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
		} else {
			if err := store.DeleteCursor(r.Context(), channelID); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
		}
	}
	if s.engine != nil {
		_ = s.engine.Reload(r.Context(), engineChannels(*cfg), engineTags(*cfg))
	}
	s.recordAudit(r, actor(r), "channel.http.cursor-reset", channelID, map[string]any{"cursor": target})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cursor": target})
}
