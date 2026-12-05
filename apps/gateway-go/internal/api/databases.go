package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

var sinkIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (s *Server) listDatabaseDrivers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"drivers": storage.ListDescriptors(),
	})
}

func (s *Server) listDatabases(w http.ResponseWriter, _ *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"sinks": []any{},
			"summary": map[string]any{
				"total": 0, "external": 0, "enabled": 0, "online": 0,
				"totalQueued": 0, "totalWritten": 0, "totalDropped": 0, "primaryReaderId": "",
			},
		})
		return
	}
	configs := s.storageMgr.ListConfigs()
	statuses := s.storageMgr.ListStatuses()
	statusByID := make(map[string]storage.SinkStatus, len(statuses))
	for _, st := range statuses {
		statusByID[st.ID] = st
	}

	items := make([]map[string]any, 0, len(configs))
	external, enabled, online := 0, 0, 0
	totalQueued, totalWritten, totalDropped := 0, 0, 0
	primaryReaderID := ""

	for _, cfg := range configs {
		st := statusByID[cfg.ID]
		redactedParams, _ := redactSecrets(cfg.Params).(map[string]any)
		if redactedParams == nil {
			redactedParams = map[string]any{}
		}
		if cfg.Driver != "sqlite" {
			external++
		}
		if cfg.Enabled {
			enabled++
		}
		if st.State == "online" {
			online++
		}
		totalQueued += st.Queued
		totalWritten += st.Written
		totalDropped += st.Dropped
		if cfg.Enabled && cfg.Routing.IsPrimaryReader {
			primaryReaderID = cfg.ID
		}
		items = append(items, map[string]any{
			"id":       cfg.ID,
			"name":     cfg.Name,
			"driver":   cfg.Driver,
			"enabled":  cfg.Enabled,
			"source":   cfg.Source,
			"readOnly": cfg.ReadOnly,
			"maxQueue": cfg.MaxQueue,
			"params":   redactedParams,
			"routing":  cfg.Routing,
			"status":   st,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"sinks": items,
		"summary": map[string]any{
			"total":           len(items),
			"external":        external,
			"enabled":         enabled,
			"online":          online,
			"totalQueued":     totalQueued,
			"totalWritten":    totalWritten,
			"totalDropped":    totalDropped,
			"primaryReaderId": primaryReaderID,
		},
	})
}

func (s *Server) createDatabase(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	var req storage.SinkConfig
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid database JSON"})
		return
	}
	req.Driver = strings.ToLower(strings.TrimSpace(req.Driver))
	if req.Driver == "" || req.Driver == "sqlite" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "driver must be a supported external time-series engine"})
		return
	}
	driver, ok := storage.GetDriver(req.Driver)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("unsupported driver %q", req.Driver)})
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	preserveSecrets(req.Params)
	if err := driver.Validate(req.Params); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		req.ID = newID("db_")
	}
	if req.ID == storage.LocalSQLiteSinkID || !sinkIDPattern.MatchString(req.ID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid sink id (use letters, digits, _ or -)"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		req.Name = driver.Descriptor().DisplayName + " (" + req.ID + ")"
	}
	req.Source = "config"
	req.ReadOnly = false
	if req.Routing.Mode == "" {
		req.Routing.Mode = "all"
	}
	if req.MaxQueue <= 0 {
		req.MaxQueue = 100000
	}

	s.configMu.Lock()
	existing := s.currentConfiguredSinksLocked()
	for _, item := range existing {
		if item.ID == req.ID {
			s.configMu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": fmt.Sprintf("database sink %q already exists", req.ID)})
			return
		}
	}
	if req.Enabled && req.Routing.IsPrimaryReader {
		for i := range existing {
			existing[i].Routing.IsPrimaryReader = false
		}
	}
	existing = append(existing, req)
	err := s.persistSinksLocked(existing)
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	s.recordAudit(r, actor(r), "database.create", req.ID, map[string]any{"driver": req.Driver, "name": req.Name, "enabled": req.Enabled})
	s.BroadcastStorageStatus()
	redactedParams, _ := redactSecrets(req.Params).(map[string]any)
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"id":       req.ID,
		"name":     req.Name,
		"driver":   req.Driver,
		"enabled":  req.Enabled,
		"source":   req.Source,
		"maxQueue": req.MaxQueue,
		"params":   redactedParams,
		"routing":  req.Routing,
	})
}

func (s *Server) updateDatabase(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid database JSON"})
		return
	}

	s.configMu.Lock()
	existing := s.currentConfiguredSinksLocked()
	idx := -1
	for i := range existing {
		if existing[i].ID == sinkID {
			idx = i
			break
		}
	}
	// 内置 local-sqlite 允许保存名称与主查询源偏好
	if idx < 0 && sinkID == storage.LocalSQLiteSinkID {
		for _, running := range s.storageMgr.ListConfigs() {
			if running.ID == storage.LocalSQLiteSinkID {
				existing = append(existing, running)
				idx = len(existing) - 1
				break
			}
		}
	}
	if idx < 0 {
		s.configMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "database sink not found"})
		return
	}

	updated := existing[idx]
	if name, ok := patch["name"].(string); ok && strings.TrimSpace(name) != "" {
		updated.Name = strings.TrimSpace(name)
	}
	if updated.ID == storage.LocalSQLiteSinkID {
		if routingRaw, ok := patch["routing"].(map[string]any); ok {
			if primary, ok := routingRaw["isPrimaryReader"].(bool); ok {
				updated.Routing.IsPrimaryReader = primary
			}
		}
		if updated.Routing.IsPrimaryReader {
			for i := range existing {
				if i != idx {
					existing[i].Routing.IsPrimaryReader = false
				}
			}
		}
		existing[idx] = updated
		err := s.persistSinksLocked(existing)
		s.configMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.recordAudit(r, actor(r), "database.update", sinkID, map[string]any{"isPrimaryReader": updated.Routing.IsPrimaryReader})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": updated.ID, "name": updated.Name, "routing": updated.Routing})
		return
	}

	if enabled, ok := patch["enabled"].(bool); ok {
		updated.Enabled = enabled
	}
	if mq, ok := patch["maxQueue"].(float64); ok && mq >= 100 {
		updated.MaxQueue = int(mq)
	}
	if paramsPatch, ok := patch["params"].(map[string]any); ok {
		preserveSecrets(paramsPatch)
		if updated.Params == nil {
			updated.Params = map[string]any{}
		}
		for k, v := range paramsPatch {
			updated.Params[k] = v
		}
	}
	if routingRaw, ok := patch["routing"].(map[string]any); ok {
		if encoded, err := json.Marshal(routingRaw); err == nil {
			var nextRouting storage.RoutingPolicy
			if json.Unmarshal(encoded, &nextRouting) == nil {
				if nextRouting.Mode == "" {
					nextRouting.Mode = "all"
				}
				updated.Routing = nextRouting
			}
		}
	}
	updated.Source = "config"
	driver, ok := storage.GetDriver(updated.Driver)
	if !ok {
		s.configMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("unsupported driver %q", updated.Driver)})
		return
	}
	if err := driver.Validate(updated.Params); err != nil {
		s.configMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if updated.Enabled && updated.Routing.IsPrimaryReader {
		for i := range existing {
			if i != idx {
				existing[i].Routing.IsPrimaryReader = false
			}
		}
	}
	existing[idx] = updated
	err := s.persistSinksLocked(existing)
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	s.recordAudit(r, actor(r), "database.update", sinkID, map[string]any{"driver": updated.Driver, "enabled": updated.Enabled, "routingMode": updated.Routing.Mode})
	s.BroadcastStorageStatus()
	redactedParams, _ := redactSecrets(updated.Params).(map[string]any)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"id":       updated.ID,
		"name":     updated.Name,
		"driver":   updated.Driver,
		"enabled":  updated.Enabled,
		"source":   updated.Source,
		"maxQueue": updated.MaxQueue,
		"params":   redactedParams,
		"routing":  updated.Routing,
	})
}

func (s *Server) deleteDatabase(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	if sinkID == storage.LocalSQLiteSinkID {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "内置 SQLite 历史库不可删除"})
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	purgeOutbox := r.URL.Query().Get("purgeOutbox") == "1" || r.URL.Query().Get("purgeOutbox") == "true"

	s.configMu.Lock()
	existing := s.currentConfiguredSinksLocked()
	next := make([]storage.SinkConfig, 0, len(existing))
	found := false
	for _, item := range existing {
		if item.ID == sinkID {
			found = true
			continue
		}
		next = append(next, item)
	}
	if !found {
		s.configMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "database sink not found"})
		return
	}

	// 检查是否有存储规则显式绑定到该数据源
	tasks := s.storageTasksSnapshot()
	var refs []string
	for _, t := range tasks {
		for _, id := range extractTaskTargetSinkIDs(t) {
			if id == sinkID {
				refs = append(refs, stringValue(t["name"]))
				break
			}
		}
	}
	if len(refs) > 0 && !force {
		s.configMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      fmt.Sprintf("该数据源正被存储规则引用（%s），请先解绑或使用强制删除", strings.Join(refs, "、")),
			"references": refs,
		})
		return
	}

	// 若强制删除，清理存储规则中的目标引用
	if len(refs) > 0 && force {
		for i, t := range tasks {
			ids := extractTaskTargetSinkIDs(t)
			filtered := make([]any, 0, len(ids))
			for _, id := range ids {
				if id != sinkID {
					filtered = append(filtered, id)
				}
			}
			t["targetSinkIds"] = filtered
			if stringValue(t["targetSinkId"]) == sinkID {
				delete(t, "targetSinkId")
			}
			tasks[i] = t
		}
		_ = s.saveStorageTasks(tasks)
	}

	err := s.persistSinksLocked(next)
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if purgeOutbox {
		_, _ = s.storageMgr.PurgeSinkOutbox(r.Context(), sinkID)
	}
	if s.taskEngine != nil {
		s.taskEngine.sync()
	}
	s.recordAudit(r, actor(r), "database.delete", sinkID, map[string]any{"force": force, "purgeOutbox": purgeOutbox})
	s.BroadcastStorageStatus()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) testDatabaseAdHoc(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	var req storage.SinkConfig
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON body"})
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	// 如果携带已存在数据源的 ID 且敏感字段为空，回填已保存的凭据以便“改地址不重输密码直接测”
	if req.ID != "" {
		preserveSecrets(req.Params)
		for _, running := range s.storageMgr.ListConfigs() {
			if running.ID == req.ID {
				for k, v := range running.Params {
					if _, exists := req.Params[k]; !exists {
						req.Params[k] = v
					}
				}
				break
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	report, err := s.storageMgr.TestAdHoc(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "report": report})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": report.OK, "report": report})
}

func (s *Server) testDatabaseByID(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	report, err := s.storageMgr.TestSink(ctx, sinkID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.BroadcastStorageStatus()
	writeJSON(w, http.StatusOK, map[string]any{"ok": report.OK, "report": report})
}

func (s *Server) initDatabaseByID(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.storageMgr.InitSink(ctx, sinkID); err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "database.init", sinkID, nil)
	s.BroadcastStorageStatus()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) inspectDatabaseSchema(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	overview, err := s.storageMgr.InspectSchema(ctx, sinkID)
	if err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "schema": overview})
}

func (s *Server) updateDatabaseRetention(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	var body storage.RetentionConfig
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.KeepDays < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "keepDays must be an integer >= 1"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.storageMgr.ApplyRetention(ctx, sinkID, body); err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	// 同步持久化 keepDays 到配置档案中
	s.configMu.Lock()
	sinks := s.currentConfiguredSinksLocked()
	changed := false
	for i := range sinks {
		if sinks[i].ID == sinkID {
			if sinks[i].Params == nil {
				sinks[i].Params = map[string]any{}
			}
			sinks[i].Params["keepDays"] = body.KeepDays
			changed = true
			break
		}
	}
	if changed {
		_ = s.persistSinksLocked(sinks)
	}
	s.configMu.Unlock()

	s.recordAudit(r, actor(r), "database.retention", sinkID, map[string]any{"keepDays": body.KeepDays})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keepDays": body.KeepDays})
}

func (s *Server) getDatabaseOutbox(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	snap, ok := s.storageMgr.OutboxSnapshot(sinkID, limit)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "database sink not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "outbox": snap})
}

func (s *Server) flushDatabaseOutbox(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	err := s.storageMgr.FlushSink(ctx, sinkID)
	s.BroadcastStorageStatus()
	snap, ok := s.storageMgr.OutboxSnapshot(sinkID, 20)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "database sink not found"})
		return
	}
	s.recordAudit(r, actor(r), "database.outbox.flush", sinkID, map[string]any{"ok": err == nil, "remaining": snap.Queued})
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error(), "outbox": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "outbox": snap})
}

func (s *Server) purgeDatabaseOutbox(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Confirm != "PURGE" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "body.confirm 必须为 'PURGE'"})
		return
	}
	purged, err := s.storageMgr.PurgeSinkOutbox(r.Context(), sinkID)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "database.outbox.purge", sinkID, map[string]any{"purged": purged})
	s.BroadcastStorageStatus()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "purged": purged})
}

func (s *Server) queryDatabaseReadOnly(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage manager unavailable"})
		return
	}
	sinkID := strings.TrimSpace(r.PathValue("sinkID"))
	var body struct {
		Query   string `json:"query"`
		MaxRows int    `json:"maxRows"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON body"})
		return
	}
	snippet := strings.TrimSpace(body.Query)
	if len(snippet) > 200 {
		snippet = snippet[:200] + "…"
	}
	res, err := s.storageMgr.QueryReadOnly(r.Context(), sinkID, body.Query, body.MaxRows)
	if err != nil {
		s.recordAudit(r, actor(r), "database.query", sinkID, map[string]any{"ok": false, "query": snippet, "error": err.Error()})
		status := http.StatusBadRequest
		errMsg := err.Error()
		if strings.Contains(errMsg, "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(errMsg, "offline") || strings.Contains(errMsg, "disabled") || strings.Contains(errMsg, "HTTP ") {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]any{"ok": false, "error": errMsg})
		return
	}
	s.recordAudit(r, actor(r), "database.query", sinkID, map[string]any{
		"ok": true, "query": snippet, "rows": res.RowCount, "durationMs": res.DurationMs, "truncated": res.Truncated,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

// currentConfiguredSinksLocked 返回当前应持久化的外部/定制数据源列表；
// 若配置文件中尚未保存任何 databases，且存在环境变量引导的默认数据源，首次编辑时自动继承以避免意外丢失。
func (s *Server) currentConfiguredSinksLocked() []storage.SinkConfig {
	configured := storage.SinkConfigsFromRaw(s.cfg().Raw["databases"])
	if len(configured) > 0 {
		return configured
	}
	if s.storageMgr == nil {
		return nil
	}
	var seeded []storage.SinkConfig
	for _, running := range s.storageMgr.ListConfigs() {
		if running.Source == "env" {
			seeded = append(seeded, running)
		}
	}
	return seeded
}

func (s *Server) persistSinksLocked(sinks []storage.SinkConfig) error {
	var rawList []any
	if len(sinks) > 0 {
		if err := roundTripJSON(sinks, &rawList); err != nil {
			return err
		}
	} else {
		rawList = []any{}
	}
	return s.persistConfigLocked(func(c *config.Config) {
		if c.Raw == nil {
			c.Raw = map[string]any{}
		}
		c.Raw["databases"] = rawList
	})
}

func extractTaskTargetSinkIDs(task map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	if arr, ok := task["targetSinkIds"].([]any); ok {
		for _, item := range arr {
			if id, ok := item.(string); ok {
				id = strings.TrimSpace(id)
				if id != "" && !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
	}
	if single := strings.TrimSpace(stringValue(task["targetSinkId"])); single != "" && !seen[single] {
		out = append(out, single)
	}
	return out
}
