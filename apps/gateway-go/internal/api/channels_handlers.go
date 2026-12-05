package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func (s *Server) channels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.Statuses())
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	var channel domain.Channel
	if err := json.NewDecoder(r.Body).Decode(&channel); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid channel JSON"})
		return
	}
	channel.ID = newID("channel-")
	if channel.Params == nil {
		channel.Params = map[string]any{}
	}
	if channel.Protocol == "SQL / RDB" && strings.EqualFold(stringValue(channel.Params["dbEngine"]), "sqlite") && channel.Port <= 0 {
		channel.Port = 1
	}
	if channel.Protocol == "HTTP / REST API" && channel.Port <= 0 {
		if strings.EqualFold(stringValue(channel.Params["scheme"]), "https") || strings.HasPrefix(strings.ToLower(stringValue(channel.Params["baseUrl"])), "https://") {
			channel.Port = 443
		} else {
			channel.Port = 80
		}
	}
	if status, msg := validateRDBChannelWritePolicy(r, channel.Protocol, nil, channel.Params); status != 0 {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	if status, msg := validateHTTPChannelWritePolicy(r, channel.Protocol, nil, channel.Params); status != 0 {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	if channel.Name == "" || channel.Protocol == "" || channel.Port < 1 || channel.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name, protocol and valid port are required"})
		return
	}
	s.configMu.Lock()
	if err := s.persistConfigLocked(func(cfg *config.Config) { cfg.Channels = append(cfg.Channels, channel) }); err != nil {
		s.configMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.configMu.Unlock()
	s.recordAudit(r, actor(r), "channel.create", channel.ID, map[string]any{"name": channel.Name, "protocol": channel.Protocol})
	writeJSON(w, http.StatusCreated, redactChannel(channel))
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	var patch map[string]any
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid channel JSON"})
		return
	}
	// 通道 ID 不可修改：忽略请求里的 "id" 字段。
	delete(patch, "id")
	// GET /api/config 返回的通道参数里口令已被清空（B4），界面原样回传时不能覆盖已存的值。
	preserveSecrets(patch)
	s.configMu.Lock()
	var result domain.Channel
	found := false
	invalid := false
	policyStatus := 0
	policyMsg := ""
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for i := range cfg.Channels {
			if cfg.Channels[i].ID == id {
				found = true
				candidate := cfg.Channels[i]
				if cfg.Channels[i].Params != nil {
					candidate.Params = make(map[string]any, len(cfg.Channels[i].Params))
					for k, v := range cfg.Channels[i].Params {
						candidate.Params[k] = v
					}
				}
				encoded, _ := json.Marshal(patch)
				if err := json.Unmarshal(encoded, &candidate); err != nil {
					invalid = true
					return false
				}
				candidate.ID = id
				if candidate.Protocol == "SQL / RDB" && strings.EqualFold(stringValue(candidate.Params["dbEngine"]), "sqlite") && candidate.Port <= 0 {
					candidate.Port = 1
				}
				if candidate.Protocol == "HTTP / REST API" && candidate.Port <= 0 {
					if strings.EqualFold(stringValue(candidate.Params["scheme"]), "https") || strings.HasPrefix(strings.ToLower(stringValue(candidate.Params["baseUrl"])), "https://") {
						candidate.Port = 443
					} else {
						candidate.Port = 80
					}
				}
				if st, msg := validateRDBChannelWritePolicy(r, candidate.Protocol, cfg.Channels[i].Params, candidate.Params); st != 0 {
					policyStatus, policyMsg = st, msg
					return false
				}
				if st, msg := validateHTTPChannelWritePolicy(r, candidate.Protocol, cfg.Channels[i].Params, candidate.Params); st != 0 {
					policyStatus, policyMsg = st, msg
					return false
				}
				if candidate.Name == "" || candidate.Protocol == "" || candidate.Port < 1 || candidate.Port > 65535 {
					invalid = true
					return false
				}
				cfg.Channels[i] = candidate
				result = candidate
				return true
			}
		}
		return false
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "channel not found"})
		return
	}
	if policyStatus != 0 {
		writeJSON(w, policyStatus, map[string]any{"ok": false, "error": policyMsg})
		return
	}
	if invalid {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name, protocol and valid port are required"})
		return
	}
	s.recordAudit(r, actor(r), "channel.update", result.ID, map[string]any{"name": result.Name, "enabled": result.Enabled})
	writeJSON(w, http.StatusOK, redactChannel(result))
}

func (s *Server) getChannelDriver(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	for _, channel := range s.cfg().Channels {
		if channel.ID == id {
			driver := "auto"
			if channel.Params != nil {
				if value, ok := channel.Params["driver"].(string); ok && value != "" {
					driver = value
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"channelId": id, "protocol": channel.Protocol, "driver": driver})
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "channel not found"})
}

func (s *Server) updateChannelDriver(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Driver string `json:"driver"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid driver JSON"})
		return
	}
	request.Driver = strings.ToLower(strings.TrimSpace(request.Driver))
	if request.Driver != "auto" && request.Driver != "go" && request.Driver != "simulation" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "driver must be auto, go or simulation"})
		return
	}
	id := r.PathValue("channelID")
	s.configMu.Lock()
	var result map[string]any
	found := false
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for i := range cfg.Channels {
			channel := &cfg.Channels[i]
			if channel.ID != id {
				continue
			}
			found = true
			if channel.Params == nil {
				channel.Params = map[string]any{}
			}
			switch request.Driver {
			case "go":
				driver, ok := goDriverForProtocol(channel.Protocol)
				if !ok {
					return false
				}
				channel.Params["driver"] = driver
			case "simulation":
				channel.Params["driver"] = "simulation"
			default:
				delete(channel.Params, "driver")
			}
			result = map[string]any{"channelId": id, "protocol": channel.Protocol, "driver": request.Driver, "params": redactSecrets(channel.Params)}
			return true
		}
		return false
	})
	s.configMu.Unlock()
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "channel not found"})
		return
	}
	if request.Driver == "go" && result == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "protocol has no Go driver"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func goDriverForProtocol(protocol string) (string, bool) {
	driver, ok := map[string]string{
		"Modbus TCP": "modbus-go", "Siemens Profinet": "s7-go",
		"Mitsubishi MELSEC": "melsec-go", "Omron FINS": "fins-go",
		"EtherNet/IP (Rockwell)": "enip-go", "SNMP": "snmp-go",
		"OPC UA": "opcua-go", "BACnet/IP": "bacnet-go",
		"MQTT / Sparkplug B": "mqtt-go", "IEC 60870-5-104": "iec104-go",
		"SQL / RDB": "rdb-go", "HTTP / REST API": "http-go",
	}[protocol]
	return driver, ok
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	s.configMu.Lock()
	found := false
	err := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		for i := range cfg.Channels {
			if cfg.Channels[i].ID == id {
				cfg.Channels = append(cfg.Channels[:i], cfg.Channels[i+1:]...)
				filtered := cfg.Tags[:0]
				for _, tag := range cfg.Tags {
					if tag.ChannelID != id {
						filtered = append(filtered, tag)
					}
				}
				cfg.Tags = filtered
				found = true
				return true
			}
		}
		return false
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "channel not found"})
		return
	}
	s.recordAudit(r, actor(r), "channel.delete", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	rtt, status, err := s.engine.TestChannel(ctx, id)
	ms := rtt.Milliseconds()
	if err != nil {
		if strings.Contains(err.Error(), "channel not found") {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"channelId": id,
			"state":     status.State,
			"rttMs":     ms,
			"latencyMs": ms,
			"detail":    err.Error(),
			"error":     err.Error(),
			"steps": []map[string]any{
				{"label": "协议握手与探测", "ok": false, "detail": err.Error()},
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"channelId": id,
		"state":     "online",
		"rttMs":     ms,
		"latencyMs": ms,
		"detail":    fmt.Sprintf("OK %dms", ms),
		"steps": []map[string]any{
			{"label": "协议握手与首点探测", "ok": true, "detail": fmt.Sprintf("RTT %dms", ms)},
		},
	})
}

func (s *Server) scheduler(w http.ResponseWriter, r *http.Request) {
	statuses := s.engine.Statuses()
	online := 0
	for _, status := range statuses {
		if status.State == "online" {
			online++
		}
	}
	stats := s.engine.ChannelStats()
	var totalSamples uint64
	var totalRate, cycleSum float64
	cycleChannels := 0
	channels := make([]map[string]any, 0, len(s.cfg().Channels))
	for _, channel := range s.cfg().Channels {
		state := "disabled"
		for _, status := range statuses {
			if status.ID == channel.ID {
				state = status.State
				break
			}
		}
		tagCount := 0
		for _, tag := range s.cfg().Tags {
			if tag.ChannelID == channel.ID {
				tagCount++
			}
		}
		st := stats[channel.ID]
		totalSamples += st.Samples
		totalRate += st.RateHz
		if st.Cycles > 0 {
			cycleSum += st.AvgCycleMs
			cycleChannels++
		}
		attempts := st.Cycles + st.Errors
		timeoutRate := 0.0
		if attempts > 0 {
			timeoutRate = float64(st.Errors) / float64(attempts)
		}
		item := map[string]any{
			"id": channel.ID, "name": channel.Name, "protocol": channel.Protocol,
			"enabled": channel.Enabled, "state": state, "pollIntervalMs": channel.PollIntervalMs,
			"tags": tagCount, "samples": st.Samples, "rateHz": round1(st.RateHz), "tx": st.Cycles, "rx": st.Cycles, "err": st.Errors,
			"timeoutRate": timeoutRate,
		}
		if st.Cycles > 0 {
			item["avgCycleMs"] = round1(st.AvgCycleMs)
		}
		if st.LastSampleAt > 0 {
			item["lastCommAt"] = st.LastSampleAt
		}
		channels = append(channels, item)
	}
	snapshot := map[string]any{
		"uptimeSec": int(time.Since(s.startedAt).Seconds()), "totalSamples": totalSamples, "rateHz": round1(totalRate),
		"onlineChannels": online, "channels": channels,
	}
	if cycleChannels > 0 {
		snapshot["avgCycleMs"] = round1(cycleSum / float64(cycleChannels))
	}
	writeJSON(w, http.StatusOK, snapshot)
}
