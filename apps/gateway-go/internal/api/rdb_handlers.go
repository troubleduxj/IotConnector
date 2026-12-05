package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

func rdbWriteParamBool(params map[string]any, key string) bool {
	if params == nil {
		return false
	}
	switch v := params[key].(type) {
	case bool:
		return v
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		return lower == "true" || lower == "1"
	case float64:
		return v != 0
	case int:
		return v != 0
	}
	return false
}

// validateRDBChannelWritePolicy 强制实施 Phase R2 受控反写策略：
// 1. 非管理员禁止开启或修改 SQL / RDB 反写开关与反写模板（403）；
// 2. 开启反写时必须在保存期通过 ValidateRDBWriteTemplate 安全校验（400）。
func validateRDBChannelWritePolicy(r *http.Request, protocol string, prevParams, nextParams map[string]any) (int, string) {
	if protocol != acquisition.ProtocolSQLRDB {
		return 0, ""
	}
	prevEnabled := rdbWriteParamBool(prevParams, "writeEnabled")
	nextEnabled := rdbWriteParamBool(nextParams, "writeEnabled")
	prevTpl := strings.TrimSpace(stringValue(prevParams["writeSqlTemplate"]))
	nextTpl := strings.TrimSpace(stringValue(nextParams["writeSqlTemplate"]))

	changed := prevEnabled != nextEnabled || prevTpl != nextTpl
	if changed && (nextEnabled || prevEnabled || nextTpl != "") {
		if !auth.RoleAtLeast(principal(r).Role, RoleAdmin) {
			return http.StatusForbidden, "只有管理员可启用或修改 SQL / RDB 受控反写模板"
		}
	}
	if nextEnabled {
		if _, err := acquisition.ValidateRDBWriteTemplate(nextTpl); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	}
	return 0, ""
}

type sqliteRDBCursorStore struct {
	db *db.DB
}

func rdbCursorKey(channelID string) string { return "rdb_cursor:" + channelID }

func (c *sqliteRDBCursorStore) GetCursor(ctx context.Context, channelID string) (string, bool) {
	if c == nil || c.db == nil || channelID == "" {
		return "", false
	}
	var val string
	if err := c.db.RO().QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, rdbCursorKey(channelID)).Scan(&val); err != nil {
		return "", false
	}
	return val, true
}

func (c *sqliteRDBCursorStore) SetCursor(ctx context.Context, channelID, value string) error {
	if c == nil || c.db == nil || channelID == "" {
		return nil
	}
	_, err := c.db.ExecContext(ctx,
		`INSERT INTO kv(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		rdbCursorKey(channelID), value)
	return err
}

func (c *sqliteRDBCursorStore) DeleteCursor(ctx context.Context, channelID string) error {
	if c == nil || c.db == nil || channelID == "" {
		return nil
	}
	_, err := c.db.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, rdbCursorKey(channelID))
	return err
}

func (s *Server) introspectChannelRDB(w http.ResponseWriter, r *http.Request) {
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
	if target.Protocol != acquisition.ProtocolSQLRDB {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not SQL / RDB"})
		return
	}

	var body struct {
		Table  string         `json:"table"`
		Host   string         `json:"host"`
		Port   int            `json:"port"`
		Params map[string]any `json:"params"`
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
	res, err := acquisition.IntrospectRDB(ctx, *target, body.Table)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (s *Server) getChannelRDBCursor(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	cfg := s.cfg()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			if ch.Protocol != acquisition.ProtocolSQLRDB {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not SQL / RDB"})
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
		store := &sqliteRDBCursorStore{db: s.state.db}
		cursor, hasCursor = store.GetCursor(r.Context(), channelID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cursor": cursor, "hasCursor": hasCursor})
}

func (s *Server) resetChannelRDBCursor(w http.ResponseWriter, r *http.Request) {
	channelID := strings.TrimSpace(r.PathValue("channelID"))
	cfg := s.cfg()
	found := false
	for _, ch := range cfg.Channels {
		if ch.ID == channelID {
			if ch.Protocol != acquisition.ProtocolSQLRDB {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel protocol is not SQL / RDB"})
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
	if s.state != nil && s.state.db != nil {
		store := &sqliteRDBCursorStore{db: s.state.db}
		if strings.TrimSpace(body.Cursor) != "" {
			if err := store.SetCursor(r.Context(), channelID, strings.TrimSpace(body.Cursor)); err != nil {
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
	// 重启引擎加载游标状态
	if s.engine != nil {
		_ = s.engine.Reload(r.Context(), engineChannels(*cfg), engineTags(*cfg))
	}
	s.recordAudit(r, actor(r), "channel.rdb.cursor-reset", channelID, map[string]any{"cursor": strings.TrimSpace(body.Cursor)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cursor": strings.TrimSpace(body.Cursor)})
}
