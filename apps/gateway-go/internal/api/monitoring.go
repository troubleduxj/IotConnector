package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

type historyPoint struct {
	TS    int64   `json:"ts"`
	Value float64 `json:"value"`
}

type persistedHistoryPoint struct {
	TagID string `json:"tagId"`
	historyPoint
}

type historyStore struct {
	mu     sync.RWMutex
	values map[string][]historyPoint
	state  *stateStore
}

// newHistoryStore 从 SQLite 恢复最近数据；legacyPath 是旧 history.jsonl，库为空时导入一次。
// 原实现每个样本打开、追加、fsync、关闭一次文件，且文件从不轮转（C3）。
func newHistoryStore(state *stateStore, legacyPath string) *historyStore {
	return &historyStore{values: state.loadHistory(context.Background(), legacyPath), state: state}
}

func (h *historyStore) add(sample acquisition.Sample) {
	if sample.Value.Number == nil {
		return
	}
	h.mu.Lock()
	point := historyPoint{TS: sample.SampledAt, Value: *sample.Value.Number}
	points := append(h.values[sample.TagID], point)
	if len(points) > historyPointsPerTag {
		points = points[len(points)-historyPointsPerTag:]
	}
	h.values[sample.TagID] = points
	h.mu.Unlock()
	h.state.addHistory(sample.TagID, point)
}

func (h *historyStore) query(tagIDs []string, start, end int64) map[string][]historyPoint {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := make(map[string][]historyPoint, len(tagIDs))
	for _, tagID := range tagIDs {
		for _, point := range h.values[tagID] {
			if (start == 0 || point.TS >= start) && (end == 0 || point.TS <= end) {
				result[tagID] = append(result[tagID], point)
			}
		}
	}
	return result
}

type alarmRule struct {
	ID             string  `json:"id"`
	TagID          string  `json:"tagId"`
	Kind           string  `json:"kind"`
	Threshold      float64 `json:"threshold"`
	Reference      float64 `json:"reference,omitempty"`
	Hysteresis     float64 `json:"hysteresis"`
	MinIntervalSec float64 `json:"minIntervalSec,omitempty"`
	Enabled        bool    `json:"enabled"`
	Message        string  `json:"message,omitempty"`
}

type alarmEvent struct {
	ID        string         `json:"id"`
	EventID   string         `json:"eventId,omitempty"`
	RuleID    string         `json:"ruleId"`
	TagID     string         `json:"tagId"`
	TagName   string         `json:"tagName"`
	Channel   string         `json:"channel"`
	State     string         `json:"state"`
	Kind      string         `json:"kind"`
	Threshold float64        `json:"threshold"`
	Value     float64        `json:"value"`
	TS        int64          `json:"ts"`
	Message   string         `json:"message,omitempty"`
	Ack       map[string]any `json:"ack,omitempty"`
	ActiveID  string         `json:"activeId,omitempty"`
}

type alarmManager struct {
	mu              sync.RWMutex
	rules           []alarmRule
	active          map[string]alarmEvent
	history         []alarmEvent // 最近 alarmHistoryLimit 条，新的在前；完整历史在 SQLite
	state           *stateStore
	last            map[string]float64
	lastTS          map[string]int64
	lastFired       map[string]time.Time
	onEvent         func(alarmEvent)
	stormLimit      int
	stormHits       []time.Time
	stormSuppressed int
}

func (a *alarmManager) recordLocked(event alarmEvent) {
	if event.EventID == "" {
		event.EventID = event.ID
	}
	a.history = append([]alarmEvent{event}, a.history...)
	if len(a.history) > alarmHistoryLimit {
		a.history = a.history[:alarmHistoryLimit]
	}
	a.state.saveAlarmEvent(event)
}

func newAlarmManager(raw any) *alarmManager {
	manager := &alarmManager{
		active:     make(map[string]alarmEvent),
		last:       make(map[string]float64),
		lastTS:     make(map[string]int64),
		lastFired:  make(map[string]time.Time),
		stormLimit: 100,
	}
	if rawMap, ok := raw.(map[string]any); ok {
		if value, ok := rawMap["stormLimitPerMin"].(float64); ok && value >= 1 {
			manager.stormLimit = int(value)
		}
	}
	if data, ok := raw.([]any); ok {
		for _, item := range data {
			encoded, _ := json.Marshal(item)
			var rule alarmRule
			if json.Unmarshal(encoded, &rule) == nil && rule.ID != "" {
				manager.rules = append(manager.rules, rule)
			}
		}
	}
	return manager
}

func (a *alarmManager) rulesSnapshot() []alarmRule {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]alarmRule(nil), a.rules...)
}

func (a *alarmManager) evaluate(tag domain.Tag, sample acquisition.Sample) {
	if sample.Value.Number == nil || sample.Quality == acquisition.QualityBad {
		return
	}
	value := *sample.Value.Number
	sampleTS := sample.SampledAt
	if sampleTS <= 0 {
		sampleTS = time.Now().UnixMilli()
	}

	var emitted []alarmEvent
	a.mu.Lock()
	if a.lastTS == nil {
		a.lastTS = make(map[string]int64)
	}
	if a.lastFired == nil {
		a.lastFired = make(map[string]time.Time)
	}
	onEvent := a.onEvent
	for _, rule := range a.rules {
		if !rule.Enabled || rule.TagID != tag.ID {
			continue
		}
		active, isActive := a.active[rule.ID]
		trigger := false
		clear := false
		switch rule.Kind {
		case "low":
			trigger = !isActive && value < rule.Threshold
			clear = isActive && value > rule.Threshold+rule.Hysteresis
		case "deviation":
			deviation := abs(value - rule.Reference)
			trigger = !isActive && deviation > rule.Threshold
			clear = isActive && deviation < rule.Threshold-rule.Hysteresis
		case "roc":
			previous, exists := a.last[rule.ID]
			prevTS := a.lastTS[rule.ID]
			a.last[rule.ID] = value
			a.lastTS[rule.ID] = sampleTS
			if exists && sampleTS > prevTS {
				dtSec := float64(sampleTS-prevTS) / 1000.0
				rate := abs(value-previous) / dtSec
				trigger = !isActive && rate > rule.Threshold
				clear = isActive && rate < rule.Threshold-rule.Hysteresis
			}
		default:
			trigger = !isActive && value > rule.Threshold
			clear = isActive && value < rule.Threshold-rule.Hysteresis
		}
		if trigger {
			now := time.Now()
			// Enforce per-rule MinIntervalSec debounce
			if rule.MinIntervalSec > 0 {
				if lastAt, ok := a.lastFired[rule.ID]; ok && now.Sub(lastAt) < time.Duration(rule.MinIntervalSec*float64(time.Second)) {
					continue
				}
			}
			cutoff := now.Add(-time.Minute)
			kept := managerHits(a.stormHits, cutoff)
			a.stormHits = kept
			if a.stormLimit > 0 && len(a.stormHits) >= a.stormLimit {
				a.stormSuppressed++
				continue
			}
			a.stormHits = append(a.stormHits, now)
			a.lastFired[rule.ID] = now
			id := newID("alm_")
			event := alarmEvent{ID: id, EventID: id, RuleID: rule.ID, TagID: tag.ID, TagName: tag.Name, Channel: tag.ChannelID, State: "Active", Kind: rule.Kind, Threshold: rule.Threshold, Value: value, TS: now.UnixMilli(), Message: rule.Message}
			a.active[rule.ID] = event
			a.recordLocked(event)
			emitted = append(emitted, event)
		} else if clear {
			// 清除事件用新 ID：持久化按 ID 存储，复用激活事件的 ID 会覆盖激活记录，历史里只剩一条。
			// ActiveID 指回被清除的激活事件，供界面关联。
			event := active
			event.ActiveID = active.ID
			id := newID("alm_")
			event.ID, event.EventID = id, id
			event.State, event.Value, event.TS = "Cleared", value, time.Now().UnixMilli()
			delete(a.active, rule.ID)
			a.recordLocked(event)
			emitted = append(emitted, event)
		}
	}
	a.mu.Unlock()

	if onEvent != nil {
		for _, ev := range emitted {
			onEvent(ev)
		}
	}
}

func managerHits(values []time.Time, cutoff time.Time) []time.Time {
	kept := values[:0]
	for _, value := range values {
		if value.After(cutoff) {
			kept = append(kept, value)
		}
	}
	return kept
}

func abs(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	ids := strings.Split(r.URL.Query().Get("tagIds"), ",")
	start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
	end, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
	intervalSec, _ := strconv.Atoi(r.URL.Query().Get("interval"))
	if intervalSec <= 0 {
		intervalSec, _ = strconv.Atoi(r.URL.Query().Get("intervalSec"))
	}
	if intervalSec < 0 {
		intervalSec = 0
	}
	if intervalSec > 86400 {
		intervalSec = 86400
	}
	series := make([]map[string]any, 0, len(ids))
	sinkID := strings.TrimSpace(r.URL.Query().Get("sinkId"))
	usedSource := storage.LocalSQLiteSinkID
	var remote map[string][]storage.HistoryPoint
	if s.storageMgr != nil {
		queryTags := make([]storage.QueryTag, 0, len(ids))
		for _, id := range ids {
			for _, tag := range s.cfg().Tags {
				if tag.ID == id {
					queryTags = append(queryTags, storage.QueryTag{ID: tag.ID, Name: tag.Name, ChannelID: tag.ChannelID})
					break
				}
			}
		}
		if points, src, err := s.storageMgr.QueryHistory(r.Context(), sinkID, queryTags, start, end, intervalSec); err == nil {
			if src != "" {
				usedSource = src
			}
			if points != nil {
				remote = points
			}
		} else if sinkID != "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error(), "source": sinkID})
			return
		}
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if remote != nil {
			rPoints := remote[id]
			data := make([]map[string]any, 0, len(rPoints))
			statPts := make([]historyPoint, 0, len(rPoints))
			for _, pt := range rPoints {
				cnt := pt.Count
				if cnt <= 0 {
					cnt = 1
				}
				minV, maxV := pt.Min, pt.Max
				if minV == 0 && maxV == 0 && pt.Value != 0 {
					minV, maxV = pt.Value, pt.Value
				}
				row := map[string]any{
					"t":   time.UnixMilli(pt.TS).UTC().Format(time.RFC3339),
					"avg": pt.Value,
					"min": minV,
					"max": maxV,
					"n":   cnt,
				}
				if pt.Quality != "" {
					row["quality"] = pt.Quality
				}
				if pt.StrVal != "" {
					row["strVal"] = pt.StrVal
				}
				data = append(data, row)
				statPts = append(statPts, historyPoint{TS: pt.TS, Value: pt.Value})
			}
			series = append(series, map[string]any{"tagId": id, "points": data, "stats": historyStats(statPts)})
			continue
		}
		points := s.historyStore.query([]string{id}, start, end)[id]
		var data []map[string]any
		if intervalSec > 0 && len(points) > 0 {
			data = downsampleLocalPoints(points, int64(intervalSec)*1000)
		} else {
			data = make([]map[string]any, 0, len(points))
			for _, point := range points {
				data = append(data, map[string]any{
					"t":   time.UnixMilli(point.TS).UTC().Format(time.RFC3339),
					"avg": point.Value,
					"min": point.Value,
					"max": point.Value,
					"n":   1,
				})
			}
		}
		series = append(series, map[string]any{"tagId": id, "points": data, "stats": historyStats(points)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "source": usedSource, "start": start, "end": end, "intervalSec": intervalSec, "series": series})
}

func downsampleLocalPoints(points []historyPoint, bucketMs int64) []map[string]any {
	if bucketMs <= 0 || len(points) == 0 {
		return nil
	}
	type agg struct {
		bucketTS int64
		sum      float64
		min      float64
		max      float64
		count    int
	}
	var buckets []agg
	for _, p := range points {
		b := (p.TS / bucketMs) * bucketMs
		if len(buckets) == 0 || buckets[len(buckets)-1].bucketTS != b {
			buckets = append(buckets, agg{bucketTS: b, sum: p.Value, min: p.Value, max: p.Value, count: 1})
		} else {
			cur := &buckets[len(buckets)-1]
			cur.sum += p.Value
			if p.Value < cur.min {
				cur.min = p.Value
			}
			if p.Value > cur.max {
				cur.max = p.Value
			}
			cur.count++
		}
	}
	out := make([]map[string]any, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, map[string]any{
			"t":   time.UnixMilli(b.bucketTS).UTC().Format(time.RFC3339),
			"avg": b.sum / float64(b.count),
			"min": b.min,
			"max": b.max,
			"n":   b.count,
		})
	}
	return out
}

func historyStats(points []historyPoint) map[string]any {
	if len(points) == 0 {
		return map[string]any{"min": nil, "max": nil, "avg": nil, "stdDev": nil, "count": 0}
	}
	minVal, maxVal, total := points[0].Value, points[0].Value, 0.0
	for _, point := range points {
		if point.Value < minVal {
			minVal = point.Value
		}
		if point.Value > maxVal {
			maxVal = point.Value
		}
		total += point.Value
	}
	avg := total / float64(len(points))
	stdDev := 0.0
	if len(points) >= 2 {
		sumSq := 0.0
		for _, point := range points {
			diff := point.Value - avg
			sumSq += diff * diff
		}
		stdDev = math.Sqrt(sumSq / float64(len(points)-1))
	}
	return map[string]any{"min": minVal, "max": maxVal, "avg": avg, "stdDev": stdDev, "count": len(points)}
}

func (s *Server) alarmResponse(w http.ResponseWriter, r *http.Request) {
	s.alarms.mu.RLock()
	active := make([]alarmEvent, 0, len(s.alarms.active))
	for _, event := range s.alarms.active {
		active = append(active, event)
	}
	history := append([]alarmEvent(nil), s.alarms.history...)
	s.alarms.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"rules": s.alarms.rulesSnapshot(), "active": active, "history": history})
}

func (s *Server) saveAlarmRulesLocked() error {
	rules := s.alarms.rulesSnapshot()
	items := make([]any, 0, len(rules))
	for _, rule := range rules {
		items = append(items, rule)
	}
	return s.commitRawLocked("alarms", items)
}

func (s *Server) createAlarm(w http.ResponseWriter, r *http.Request) {
	var rule alarmRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid alarm JSON"})
		return
	}
	rule.ID = fmt.Sprintf("alarm-%d", time.Now().UnixNano())
	if rule.TagID == "" || rule.Threshold == 0 && rule.Kind == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "tagId, kind and threshold are required"})
		return
	}
	if rule.Kind == "" {
		rule.Kind = "high"
	}
	s.configMu.Lock()
	s.alarms.mu.Lock()
	s.alarms.rules = append(s.alarms.rules, rule)
	s.alarms.mu.Unlock()
	err := s.saveAlarmRulesLocked()
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "alarm.create", rule.ID, map[string]any{"tagId": rule.TagID, "kind": rule.Kind, "threshold": rule.Threshold})
	writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) updateAlarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("alarmID")
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid alarm JSON"})
		return
	}
	s.configMu.Lock()
	var result alarmRule
	found := false
	s.alarms.mu.Lock()
	for i := range s.alarms.rules {
		if s.alarms.rules[i].ID == id {
			encoded, _ := json.Marshal(patch)
			_ = json.Unmarshal(encoded, &s.alarms.rules[i])
			result, found = s.alarms.rules[i], true
			break
		}
	}
	s.alarms.mu.Unlock()
	err := s.saveAlarmRulesLocked()
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "alarm rule not found"})
		return
	}
	s.recordAudit(r, actor(r), "alarm.update", id, map[string]any{"enabled": result.Enabled, "threshold": result.Threshold})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) deleteAlarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("alarmID")
	s.configMu.Lock()
	s.alarms.mu.Lock()
	found := false
	for i := range s.alarms.rules {
		if s.alarms.rules[i].ID == id {
			s.alarms.rules = append(s.alarms.rules[:i], s.alarms.rules[i+1:]...)
			delete(s.alarms.active, id)
			found = true
			break
		}
	}
	s.alarms.mu.Unlock()
	err := s.saveAlarmRulesLocked()
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "alarm rule not found"})
		return
	}
	s.recordAudit(r, actor(r), "alarm.delete", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) alarmHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tagID := strings.TrimSpace(q.Get("tagId"))
	state := strings.TrimSpace(q.Get("state"))
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	end, _ := strconv.ParseInt(q.Get("end"), 10, 64)

	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))
	if page < 0 {
		page = 0
	}
	if limit <= 0 {
		if pageSize > 0 {
			limit = pageSize
		} else {
			limit = 50
		}
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	if q.Get("offset") == "" && page > 0 {
		offset = page * limit
	}
	filter := alarmHistoryFilter{TagID: tagID, State: state, Start: start, End: end, Limit: limit, Offset: offset}

	if s.alarms.state != nil {
		events, total, err := s.alarms.state.queryAlarmHistoryFiltered(r.Context(), filter)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": events, "total": total, "limit": limit, "offset": offset, "page": offset / limit, "pageSize": limit})
		return
	}

	s.alarms.mu.RLock()
	history := append([]alarmEvent(nil), s.alarms.history...)
	s.alarms.mu.RUnlock()
	filtered := make([]alarmEvent, 0, len(history))
	for _, ev := range history {
		if ev.EventID == "" {
			ev.EventID = ev.ID
		}
		if tagID != "" && ev.TagID != tagID {
			continue
		}
		if state != "" && !strings.EqualFold(ev.State, state) {
			continue
		}
		if start > 0 && ev.TS < start {
			continue
		}
		if end > 0 && ev.TS > end {
			continue
		}
		filtered = append(filtered, ev)
	}
	total := len(filtered)
	if offset >= total {
		filtered = []alarmEvent{}
	} else {
		endIdx := offset + limit
		if endIdx > total {
			endIdx = total
		}
		filtered = filtered[offset:endIdx]
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": filtered, "total": total, "limit": limit, "offset": offset, "page": offset / limit, "pageSize": limit})
}

func (s *Server) ackAlarm(w http.ResponseWriter, r *http.Request) {
	eventID := r.PathValue("eventID")
	var request struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&request)
	who := actor(r)
	ackInfo := map[string]any{"user": who, "ts": time.Now().UnixMilli(), "note": request.Note}

	s.alarms.mu.Lock()
	var result *alarmEvent
	for i := range s.alarms.history {
		if s.alarms.history[i].ID == eventID {
			s.alarms.history[i].Ack = ackInfo
			if s.alarms.history[i].EventID == "" {
				s.alarms.history[i].EventID = s.alarms.history[i].ID
			}
			cp := s.alarms.history[i]
			result = &cp
			s.alarms.state.saveAlarmEvent(cp)
			break
		}
	}
	if result != nil {
		for ruleID, event := range s.alarms.active {
			if event.ID == eventID {
				event.Ack = result.Ack
				s.alarms.active[ruleID] = event
			}
		}
	}
	s.alarms.mu.Unlock()

	// Fallback to SQLite for historical events older than the 200-item in-memory cache.
	if result == nil && s.alarms.state != nil {
		if stored, found, err := s.alarms.state.getAlarmEvent(r.Context(), eventID); err == nil && found {
			stored.Ack = ackInfo
			s.alarms.state.saveAlarmEvent(stored)
			result = &stored
		}
	}
	if result == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "alarm event not found"})
		return
	}
	s.recordAudit(r, who, "alarm.ack", eventID, map[string]any{"note": request.Note, "tagId": result.TagID})
	writeJSON(w, http.StatusOK, result)
}
