package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

func (s *Server) storageTasksSnapshot() []map[string]any {
	items, ok := s.cfg().Raw["storageTasks"].([]any)
	if !ok {
		return []map[string]any{}
	}
	result := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if task, ok := item.(map[string]any); ok {
			result = append(result, config.DeepCopyMap(task))
		}
	}
	return result
}

func cloneMap(input map[string]any) map[string]any {
	result := make(map[string]any, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}

func (s *Server) saveStorageTasks(tasks []map[string]any) error {
	items := make([]any, 0, len(tasks))
	for _, task := range tasks {
		items = append(items, task)
	}
	return s.commitRawLocked("storageTasks", items)
}

func (s *Server) storageTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.storageTasksSnapshot())
}

func (s *Server) storageTaskStats(w http.ResponseWriter, r *http.Request) {
	result := s.taskEngine.stats()
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) createStorageTask(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid storage task JSON"})
		return
	}
	if strings.TrimSpace(stringValue(body["name"])) == "" || strings.TrimSpace(stringValue(body["tableName"])) == "" || body["trigger"] == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "name, tableName & trigger required"})
		return
	}
	task := cloneMap(body)
	task["id"] = newID("stk_")
	if _, ok := task["enabled"]; !ok {
		task["enabled"] = true
	}
	if _, ok := task["mappings"]; !ok {
		task["mappings"] = []any{}
	}
	s.configMu.Lock()
	tasks := s.storageTasksSnapshot()
	tasks = append(tasks, task)
	err := s.saveStorageTasks(tasks)
	s.configMu.Unlock()
	s.taskEngine.sync()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) updateStorageTask(w http.ResponseWriter, r *http.Request) {
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid storage task JSON"})
		return
	}
	id := r.PathValue("taskID")
	s.configMu.Lock()
	tasks := s.storageTasksSnapshot()
	var result map[string]any
	for i, task := range tasks {
		if task["id"] == id {
			for key, value := range patch {
				if key != "id" {
					task[key] = value
				}
			}
			tasks[i], result = task, task
			break
		}
	}
	if result == nil {
		s.configMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "task not found"})
		return
	}
	err := s.saveStorageTasks(tasks)
	s.configMu.Unlock()
	s.taskEngine.sync()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) deleteStorageTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("taskID")
	s.configMu.Lock()
	tasks := s.storageTasksSnapshot()
	filtered := make([]map[string]any, 0, len(tasks))
	found := false
	for _, task := range tasks {
		if task["id"] == id {
			found = true
			continue
		}
		filtered = append(filtered, task)
	}
	err := s.saveStorageTasks(filtered)
	s.configMu.Unlock()
	s.taskEngine.sync()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "task not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tableDropped": false})
}

func stringValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

type storageTaskEngine struct {
	host       runtimeHost
	mu         sync.Mutex
	timers     map[string]*time.Ticker
	cycleStop  chan struct{}
	workerStop chan struct{}
	queue      chan map[string]any
	closed     bool
	statsMap   map[string]map[string]any
	writeTimes map[string][]int64
	last       map[string]float64
	edge       map[string]bool
	condState  map[string]bool
	ensuredTbl map[string]bool
}

func newStorageTaskEngine(host runtimeHost) *storageTaskEngine {
	engine := &storageTaskEngine{
		host:       host,
		timers:     make(map[string]*time.Ticker),
		workerStop: make(chan struct{}),
		queue:      make(chan map[string]any, 256),
		statsMap:   make(map[string]map[string]any),
		writeTimes: make(map[string][]int64),
		last:       make(map[string]float64),
		edge:       make(map[string]bool),
		condState:  make(map[string]bool),
		ensuredTbl: make(map[string]bool),
	}
	go engine.writeWorker()
	engine.sync()
	return engine
}

func (e *storageTaskEngine) writeWorker() {
	for {
		select {
		case task := <-e.queue:
			e.writeSnapshot(task)
		case <-e.workerStop:
			return
		}
	}
}

func (e *storageTaskEngine) enqueueSnapshot(task map[string]any) {
	mgr := e.host.storageManager()
	if mgr == nil || !mgr.HasSnapshotSink() {
		return
	}
	select {
	case e.queue <- task:
	case <-e.workerStop:
	default:
		// 队列已满时不阻塞采集热路径，计一次丢弃错误
		e.record(stringValue(task["id"]), false, fmt.Errorf("storage task queue full"))
	}
}

func (e *storageTaskEngine) stopCyclesLocked() {
	if e.cycleStop != nil {
		close(e.cycleStop)
		e.cycleStop = nil
	}
	for _, timer := range e.timers {
		timer.Stop()
	}
	e.timers = make(map[string]*time.Ticker)
}

func (e *storageTaskEngine) close() {
	e.mu.Lock()
	alreadyClosed := e.closed
	e.closed = true
	e.stopCyclesLocked()
	e.mu.Unlock()
	if !alreadyClosed {
		close(e.workerStop)
	}
}

func (e *storageTaskEngine) sync() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopCyclesLocked()
	e.ensuredTbl = make(map[string]bool)
	if e.closed {
		return
	}
	genStop := make(chan struct{})
	e.cycleStop = genStop
	tasks := e.host.storageTasksSnapshot()
	for _, task := range tasks {
		if !boolValue(task["enabled"], true) || stringValue(task["id"]) == "" {
			continue
		}
		trigger, _ := task["trigger"].(map[string]any)
		mgr := e.host.storageManager()
		if stringValue(trigger["mode"]) != "cycle" || mgr == nil || !mgr.HasSnapshotSink() {
			continue
		}
		interval := intValue(trigger["intervalMs"], 1000)
		if interval < 200 {
			interval = 200
		}
		ticker := time.NewTicker(time.Duration(interval) * time.Millisecond)
		e.timers[stringValue(task["id"])] = ticker
		go e.runCycle(task, ticker, genStop)
	}
}

func (e *storageTaskEngine) runCycle(task map[string]any, ticker *time.Ticker, stop <-chan struct{}) {
	for {
		select {
		case <-ticker.C:
			e.enqueueSnapshot(task)
		case <-stop:
			return
		}
	}
}

func (e *storageTaskEngine) onSample(sample acquisition.Sample) {
	value, isNum := sampleNumber(sample)
	for _, task := range e.host.storageTasksSnapshot() {
		if !boolValue(task["enabled"], true) {
			continue
		}
		trigger, _ := task["trigger"].(map[string]any)
		switch stringValue(trigger["mode"]) {
		case "deadband":
			if !isNum || stringValue(trigger["tagId"]) != sample.TagID {
				continue
			}
			taskID := stringValue(task["id"])
			e.mu.Lock()
			previous, exists := e.last[taskID]
			e.last[taskID] = value
			e.mu.Unlock()
			if exists && abs(value-previous) >= floatValue(trigger["deadband"], 0) {
				e.enqueueSnapshot(task)
			}
		case "condition":
			expr := strings.TrimSpace(stringValue(trigger["expression"]))
			if expr == "" {
				continue
			}
			matched := e.evalCondition(expr)
			taskID := stringValue(task["id"])
			e.mu.Lock()
			prev := e.condState[taskID]
			e.condState[taskID] = matched
			e.mu.Unlock()
			if matched && !prev {
				e.enqueueSnapshot(task)
			}
		case "edge":
			// Boolean edge triggers are handled by the bool branch below.
		}
	}
}

func (e *storageTaskEngine) onBoolSample(sample acquisition.Sample) {
	if sample.Value.Bool == nil {
		return
	}
	for _, task := range e.host.storageTasksSnapshot() {
		trigger, _ := task["trigger"].(map[string]any)
		if !boolValue(task["enabled"], true) || stringValue(trigger["mode"]) != "edge" || stringValue(trigger["tagId"]) != sample.TagID {
			continue
		}
		taskID := stringValue(task["id"])
		current := *sample.Value.Bool
		e.mu.Lock()
		previous := e.edge[taskID]
		e.edge[taskID] = current
		e.mu.Unlock()
		direction := stringValue(trigger["edge"])
		if (direction == "rising" && !previous && current) || (direction == "falling" && previous && !current) {
			e.enqueueSnapshot(task)
		}
	}
}

func (e *storageTaskEngine) evalCondition(expr string) bool {
	values := make(map[string]any)
	eng := e.host.acquisition()
	if eng != nil {
		for _, tag := range e.host.cfg().Tags {
			if val := eng.SnapshotValue(tag.ID); val != nil {
				values[tag.ID] = val
				values[tag.Name] = val
			}
		}
	}
	return evalConditionExpr(expr, values)
}

// evalConditionExpr evaluates simple industrial boolean expressions combining
// comparisons (>, >=, <, <=, ==, !=) with && and ||.
func evalConditionExpr(expr string, values map[string]any) bool {
	orParts := strings.Split(expr, "||")
	for _, orPart := range orParts {
		andParts := strings.Split(orPart, "&&")
		allTrue := true
		for _, clause := range andParts {
			if !evalComparisonClause(strings.TrimSpace(clause), values) {
				allTrue = false
				break
			}
		}
		if allTrue && len(andParts) > 0 {
			return true
		}
	}
	return false
}

func evalComparisonClause(clause string, values map[string]any) bool {
	if clause == "" {
		return false
	}
	for _, op := range []string{">=", "<=", "!=", "==", ">", "<"} {
		if idx := strings.Index(clause, op); idx > 0 {
			left := strings.TrimSpace(clause[:idx])
			right := strings.TrimSpace(clause[idx+len(op):])
			lv, okL := resolveConditionOperand(left, values)
			rv, okR := resolveConditionOperand(right, values)
			if !okL || !okR {
				return false
			}
			return compareConditionValues(lv, rv, op)
		}
	}
	// Bare boolean tag/literal
	if v, ok := resolveConditionOperand(clause, values); ok {
		if b, isBool := v.(bool); isBool {
			return b
		}
		if n, isNum := v.(float64); isNum {
			return n != 0
		}
	}
	return false
}

func resolveConditionOperand(token string, values map[string]any) (any, bool) {
	if v, ok := values[token]; ok {
		return v, true
	}
	lower := strings.ToLower(token)
	if lower == "true" {
		return true, true
	}
	if lower == "false" {
		return false, true
	}
	if len(token) >= 2 && ((token[0] == '\'' && token[len(token)-1] == '\'') || (token[0] == '"' && token[len(token)-1] == '"')) {
		return token[1 : len(token)-1], true
	}
	if n, err := strconv.ParseFloat(token, 64); err == nil {
		return n, true
	}
	return nil, false
}

func compareConditionValues(lv, rv any, op string) bool {
	ln, lok := toConditionFloat(lv)
	rn, rok := toConditionFloat(rv)
	if lok && rok {
		switch op {
		case ">":
			return ln > rn
		case ">=":
			return ln >= rn
		case "<":
			return ln < rn
		case "<=":
			return ln <= rn
		case "==":
			return ln == rn
		case "!=":
			return ln != rn
		}
	}
	ls, rs := fmt.Sprint(lv), fmt.Sprint(rv)
	switch op {
	case "==":
		return ls == rs
	case "!=":
		return ls != rs
	default:
		return false
	}
}

func toConditionFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func tdColumnType(dataType string) string {
	switch strings.ToLower(dataType) {
	case "bool":
		return "BOOL"
	case "string":
		return "NCHAR(256)"
	default:
		return "DOUBLE"
	}
}

func (e *storageTaskEngine) writeSnapshot(task map[string]any) {
	mgr := e.host.storageManager()
	if mgr == nil {
		return
	}
	mappings, _ := task["mappings"].([]any)
	if len(mappings) == 0 {
		return
	}
	tagTypes := make(map[string]string, len(e.host.cfg().Tags))
	for _, t := range e.host.cfg().Tags {
		tagTypes[t.ID] = t.DataType
	}
	fields := make([]storage.SnapshotField, 0, len(mappings))
	for _, raw := range mappings {
		mapping, _ := raw.(map[string]any)
		column := sanitizeSQLName(stringValue(mapping["column"]))
		tagID := stringValue(mapping["tagId"])
		if column == "" || tagID == "" {
			continue
		}
		fields = append(fields, storage.SnapshotField{
			Column:   column,
			DataType: tagTypes[tagID],
			Value:    e.host.acquisition().SnapshotValue(tagID),
		})
	}
	if len(fields) == 0 {
		return
	}
	table := sanitizeSQLName(stringValue(task["tableName"]))
	if table == "" {
		table = sanitizeSQLName(stringValue(task["table"]))
	}
	if table == "" {
		return
	}
	batchID := ""
	if batchTagID := strings.TrimSpace(stringValue(task["batchTagId"])); batchTagID != "" {
		if v := e.host.acquisition().SnapshotValue(batchTagID); v != nil {
			batchID = fmt.Sprint(v)
		}
	}
	rec := storage.SnapshotRecord{
		Table:     table,
		Timestamp: time.Now().UnixMilli(),
		BatchID:   batchID,
		Fields:    fields,
	}
	targetSinkIDs := extractTaskTargetSinkIDs(task)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mgr.WriteSnapshot(ctx, targetSinkIDs, rec); err != nil {
		e.record(stringValue(task["id"]), false, err)
		return
	}
	e.record(stringValue(task["id"]), true, nil)
}

func (s *Server) storageDB() string {
	if s.storageMgr == nil {
		return "factory_bridge"
	}
	_, database := s.storageMgr.DefaultConfigSummary()
	if database == "" {
		return "factory_bridge"
	}
	return database
}

func (e *storageTaskEngine) record(id string, success bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	stat := e.statsMap[id]
	if stat == nil {
		stat = map[string]any{"writes": 0, "errors": 0, "ratePerMin": 0}
		e.statsMap[id] = stat
	}
	if success {
		nowMs := time.Now().UnixMilli()
		stat["writes"] = intValue(stat["writes"], 0) + 1
		stat["lastWriteAt"] = nowMs
		cutoff := nowMs - 60_000
		times := append(e.writeTimes[id], nowMs)
		start := 0
		for start < len(times) && times[start] < cutoff {
			start++
		}
		e.writeTimes[id] = times[start:]
		stat["ratePerMin"] = len(e.writeTimes[id])
	} else {
		stat["errors"] = intValue(stat["errors"], 0) + 1
		if err != nil {
			stat["lastError"] = err.Error()
		}
	}
}

func (e *storageTaskEngine) stats() map[string]map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	nowMs := time.Now().UnixMilli()
	cutoff := nowMs - 60_000
	out := make(map[string]map[string]any, len(e.statsMap))
	for id, stat := range e.statsMap {
		cloned := cloneMap(stat)
		times := e.writeTimes[id]
		start := 0
		for start < len(times) && times[start] < cutoff {
			start++
		}
		e.writeTimes[id] = times[start:]
		cloned["ratePerMin"] = len(e.writeTimes[id])
		out[id] = cloned
	}
	for _, task := range e.host.storageTasksSnapshot() {
		id := stringValue(task["id"])
		if _, ok := out[id]; !ok {
			out[id] = map[string]any{"writes": 0, "errors": 0, "ratePerMin": 0}
		}
	}
	return out
}

func boolValue(value any, fallback bool) bool {
	if v, ok := value.(bool); ok {
		return v
	}
	return fallback
}
func intValue(value any, fallback int) int {
	if v, ok := value.(float64); ok {
		return int(v)
	}
	if v, ok := value.(int); ok {
		return v
	}
	return fallback
}
func floatValue(value any, fallback float64) float64 {
	if v, ok := value.(float64); ok {
		return v
	}
	return fallback
}
func sanitizeSQLName(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func sqlValue(value any) string {
	switch v := value.(type) {
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	default:
		return "NULL"
	}
}
func sampleNumber(sample acquisition.Sample) (float64, bool) {
	if sample.Value.Number == nil {
		return 0, false
	}
	return *sample.Value.Number, true
}
