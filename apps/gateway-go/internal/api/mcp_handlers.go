package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/audit"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
	"github.com/factorybridge/iotconnector/gateway-go/internal/version"
)

type mcpClientIPKey struct{}

func mcpClientIP(ctx context.Context) string {
	if ip, ok := ctx.Value(mcpClientIPKey{}).(string); ok && ip != "" {
		return ip
	}
	return "unknown"
}

func (s *Server) recordMCPAudit(ctx context.Context, caller mcp.Caller, action, target string, detail map[string]any) {
	if s.audit == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["ip"] = mcpClientIP(ctx)
	who := "mcp:" + caller.Username
	if err := s.audit.Record(audit.Event{
		Actor:  who,
		Action: action,
		Target: target,
		Detail: detail,
	}); err != nil {
		log.Printf("mcp audit write failed: %v", err)
	}
}

type mcpRateLimiter struct {
	mu      sync.Mutex
	buckets map[string][]time.Time
}

func newMCPRateLimiter() *mcpRateLimiter {
	return &mcpRateLimiter{buckets: make(map[string][]time.Time)}
}

// Allow enforces a 1-minute sliding window request cap per authenticated caller key.
func (l *mcpRateLimiter) Allow(key string, limit int) bool {
	if l == nil || limit <= 0 {
		return true
	}
	now := time.Now()
	cutoff := now.Add(-time.Minute)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 4096 {
		for k, hits := range l.buckets {
			if len(hits) == 0 || hits[len(hits)-1].Before(cutoff) {
				delete(l.buckets, k)
			}
		}
	}
	hits := l.buckets[key]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		l.buckets[key] = kept
		return false
	}
	l.buckets[key] = append(kept, now)
	return true
}

// mcpEndpoint handles Streamable HTTP requests on POST / GET / DELETE /mcp.
func (s *Server) mcpEndpoint(w http.ResponseWriter, r *http.Request) {
	mcpCfg := s.mcpConfig()
	if !mcpCfg.Enabled {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(mcp.Response{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   mcp.NewRPCError(mcp.CodeForbidden, "MCP server is disabled in gateway configuration"),
		})
		return
	}
	p := principal(r)
	caller := mcp.Caller{
		Username:        actor(r),
		Role:            p.Role,
		AllowWriteTools: mcpCfg.AllowWriteTools,
	}
	ctx := context.WithValue(r.Context(), mcpClientIPKey{}, s.clientKey(r))
	if r.Method == http.MethodPost && s.mcpLimiter != nil {
		bucketKey := p.UserID
		if bucketKey == "" {
			bucketKey = caller.Username
		}
		if !s.mcpLimiter.Allow(bucketKey, mcpCfg.RateLimitPerMin) {
			s.recordMCPAudit(ctx, caller, "mcp.ratelimit.exceeded", bucketKey, map[string]any{"limitPerMin": mcpCfg.RateLimitPerMin})
			w.Header().Set("Retry-After", "60")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(mcp.Response{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   mcp.NewRPCError(-32029, fmt.Sprintf("MCP rate limit exceeded (%d requests/min); retry after 60s", mcpCfg.RateLimitPerMin)),
			})
			return
		}
	}
	s.mcpServer.ServeHTTP(w, r.WithContext(ctx), caller)
}

func (s *Server) buildMCPServer() *mcp.Server {
	srv := mcp.NewServer(
		mcp.ServerInfo{
			Name:    "FactoryBridge Industrial Gateway",
			Version: version.Version,
		},
		"FactoryBridge IIoT Edge Gateway MCP Server. Use read-only observation tools to inspect channels, tags, live telemetry, history, alarms, device shadows, TSDB sinks, and device templates. Diagnostic tools inspect frames, test connectivity, and browse OPC UA nodes. Write tools are disabled by default and strictly guarded by RBAC, tag/channel allowlists, and engineering bounds.",
	)

	s.registerMCPReadTools(srv)
	s.registerMCPDiagnosticTools(srv)
	s.registerMCPWriteTools(srv)
	s.registerMCPResources(srv)
	s.registerMCPPrompts(srv)
	return srv
}

// --- A. Read-Only Observation Tools (10 tools) ---

func (s *Server) registerMCPReadTools(srv *mcp.Server) {
	// 1. get_gateway_health
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "get_gateway_health",
			Description: "Get overall gateway health, version, uptime, channel online/offline counts, tag count, active alarms, acquisition latency KPIs, and multi-TSDB storage status.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Annotations: &mcp.ToolAnnotations{Title: "Get Gateway Health", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, _ json.RawMessage) (mcp.ToolCallResult, error) {
			return mcp.JSONResult(s.buildGatewayOverview()), nil
		},
	})

	// 2. list_channels
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "list_channels",
			Description: "List configured industrial acquisition channels (secrets redacted) with real-time state, tag counts, and cycle latency stats. Supports optional filtering by protocol, state, or search term.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"protocol": map[string]any{"type": "string", "description": "Filter by protocol name (case-insensitive substring, e.g. 'Modbus', 'OPC UA', 'S7')"},
					"state":    map[string]any{"type": "string", "description": "Filter by live state: online, offline, connecting, disabled, error"},
					"search":   map[string]any{"type": "string", "description": "Filter by channel id, name, or host substring"},
					"limit":    map[string]any{"type": "integer", "description": "Maximum channels to return (default 50, max 200)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "List Channels", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				Protocol string `json:"protocol"`
				State    string `json:"state"`
				Search   string `json:"search"`
				Limit    int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &args)
			limit := clampInt(args.Limit, 50, 1, 200)
			items := s.buildRedactedChannelSummaries(args.Protocol, args.State, args.Search)
			total := len(items)
			truncated := false
			if len(items) > limit {
				items = items[:limit]
				truncated = true
			}
			return mcp.JSONResult(map[string]any{
				"total":     total,
				"returned":  len(items),
				"truncated": truncated,
				"channels":  items,
			}), nil
		},
	})

	// 3. list_tags
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "list_tags",
			Description: "List configured telemetry tags with pagination and filtering by channelId, dataType, or search keyword. Optionally attach current live values.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"channelId":   map[string]any{"type": "string", "description": "Filter tags belonging to this channel ID"},
					"search":      map[string]any{"type": "string", "description": "Case-insensitive substring match against tag id, name, address, or description"},
					"dataType":    map[string]any{"type": "string", "description": "Filter by dataType (e.g. Float, Int16, Bool, String)"},
					"limit":       map[string]any{"type": "integer", "description": "Page size (default 50, max 200)"},
					"offset":      map[string]any{"type": "integer", "description": "Pagination offset (default 0)"},
					"includeLive": map[string]any{"type": "boolean", "description": "Attach current live value, quality, and timestamp to each tag"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "List Tags", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				ChannelID   string `json:"channelId"`
				Search      string `json:"search"`
				DataType    string `json:"dataType"`
				Limit       int    `json:"limit"`
				Offset      int    `json:"offset"`
				IncludeLive bool   `json:"includeLive"`
			}
			_ = json.Unmarshal(raw, &args)
			limit := clampInt(args.Limit, 50, 1, 200)
			offset := max(args.Offset, 0)
			search := strings.ToLower(strings.TrimSpace(args.Search))
			dtFilter := strings.ToLower(strings.TrimSpace(args.DataType))
			chFilter := strings.TrimSpace(args.ChannelID)

			cfg := s.cfg()
			matched := make([]domain.Tag, 0, len(cfg.Tags))
			for _, tag := range cfg.Tags {
				if chFilter != "" && tag.ChannelID != chFilter {
					continue
				}
				if dtFilter != "" && !strings.EqualFold(tag.DataType, dtFilter) {
					continue
				}
				if search != "" {
					hay := strings.ToLower(tag.ID + " " + tag.Name + " " + tag.Address + " " + tag.Description)
					if !strings.Contains(hay, search) {
						continue
					}
				}
				matched = append(matched, tag)
			}

			total := len(matched)
			var page []domain.Tag
			if offset < total {
				end := min(offset+limit, total)
				page = matched[offset:end]
			}

			var liveMap map[string]acquisition.Sample
			if args.IncludeLive {
				liveMap = s.snapshotMap()
			}

			items := make([]map[string]any, 0, len(page))
			for _, tag := range page {
				row := map[string]any{
					"id":          tag.ID,
					"channelId":   tag.ChannelID,
					"name":        tag.Name,
					"address":     tag.Address,
					"dataType":    tag.DataType,
					"unit":        tag.Unit,
					"scale":       tag.Scale,
					"offset":      tag.Offset,
					"description": tag.Description,
				}
				if tag.EngMin != nil {
					row["engMin"] = *tag.EngMin
				}
				if tag.EngMax != nil {
					row["engMax"] = *tag.EngMax
				}
				if liveMap != nil {
					if sample, ok := liveMap[tag.ID]; ok {
						row["live"] = map[string]any{
							"value":   wireValue(sample.Value),
							"quality": sample.Quality,
							"ts":      sample.SampledAt,
						}
					}
				}
				items = append(items, row)
			}

			return mcp.JSONResult(map[string]any{
				"total":   total,
				"offset":  offset,
				"limit":   limit,
				"hasMore": offset+len(items) < total,
				"tags":    items,
			}), nil
		},
	})

	// 4. read_live_values
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "read_live_values",
			Description: "Read latest live values, quality codes (Good/Uncertain/Bad), and timestamps for specific tagIds or all tags in a channel.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tagIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of tag IDs to read (max 200)"},
					"channelId": map[string]any{"type": "string", "description": "Optional channel ID to read all tags belonging to that channel"},
					"limit":     map[string]any{"type": "integer", "description": "Max items returned (default 100, max 200)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Read Live Values", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				TagIDs    []string `json:"tagIds"`
				ChannelID string   `json:"channelId"`
				Limit     int      `json:"limit"`
			}
			_ = json.Unmarshal(raw, &args)
			limit := clampInt(args.Limit, 100, 1, 200)
			cfg := s.cfg()
			tagByID := make(map[string]domain.Tag, len(cfg.Tags))
			for _, t := range cfg.Tags {
				tagByID[t.ID] = t
			}
			snap := s.snapshotMap()

			targetIDs := make([]string, 0)
			if len(args.TagIDs) > 0 {
				targetIDs = uniqueNonEmptyStrings(args.TagIDs)
			} else if strings.TrimSpace(args.ChannelID) != "" {
				chID := strings.TrimSpace(args.ChannelID)
				for _, t := range cfg.Tags {
					if t.ChannelID == chID {
						targetIDs = append(targetIDs, t.ID)
					}
				}
			} else {
				for _, t := range cfg.Tags {
					targetIDs = append(targetIDs, t.ID)
				}
			}

			total := len(targetIDs)
			truncated := false
			if len(targetIDs) > limit {
				targetIDs = targetIDs[:limit]
				truncated = true
			}

			values := make([]map[string]any, 0, len(targetIDs))
			for _, id := range targetIDs {
				tag, known := tagByID[id]
				item := map[string]any{"tagId": id}
				if known {
					item["name"] = tag.Name
					item["channelId"] = tag.ChannelID
					item["unit"] = tag.Unit
					item["dataType"] = tag.DataType
				}
				if sample, ok := snap[id]; ok {
					item["hasSample"] = true
					item["value"] = wireValue(sample.Value)
					item["quality"] = sample.Quality
					item["ts"] = sample.SampledAt
					if sample.SampledAt > 0 {
						item["isoTime"] = time.UnixMilli(sample.SampledAt).UTC().Format(time.RFC3339)
					}
				} else {
					item["hasSample"] = false
					item["value"] = nil
					item["quality"] = "NoData"
				}
				values = append(values, item)
			}

			return mcp.JSONResult(map[string]any{
				"total":     total,
				"returned":  len(values),
				"truncated": truncated,
				"values":    values,
			}), nil
		},
	})

	// 5. query_tag_history
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "query_tag_history",
			Description: "Query historical trend points and summary statistics (min, max, avg, stdDev, latest) for up to 10 tags over a time window, automatically downsampled to protect context size.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"tagIds"},
				"properties": map[string]any{
					"tagIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "1 to 10 tag IDs"},
					"minutes":   map[string]any{"type": "integer", "description": "Lookback window in minutes when startMs is omitted (default 60, max 10080)"},
					"startMs":   map[string]any{"type": "integer", "description": "Optional start timestamp in Unix milliseconds"},
					"endMs":     map[string]any{"type": "integer", "description": "Optional end timestamp in Unix milliseconds (default now)"},
					"maxPoints": map[string]any{"type": "integer", "description": "Maximum points per tag series (default 100, max 500)"},
					"sinkId":    map[string]any{"type": "string", "description": "Optional TSDB sinkId to query (default primary reader or local SQLite)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Query Tag History", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(ctx context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				TagIDs    []string `json:"tagIds"`
				Minutes   int      `json:"minutes"`
				StartMs   int64    `json:"startMs"`
				EndMs     int64    `json:"endMs"`
				MaxPoints int      `json:"maxPoints"`
				SinkID    string   `json:"sinkId"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			tagIDs := uniqueNonEmptyStrings(args.TagIDs)
			if len(tagIDs) == 0 {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "tagIds must include at least 1 tag ID")
			}
			if len(tagIDs) > 10 {
				tagIDs = tagIDs[:10]
			}
			maxPts := clampInt(args.MaxPoints, 100, 10, 500)
			nowMs := time.Now().UnixMilli()
			endMs := args.EndMs
			if endMs <= 0 {
				endMs = nowMs
			}
			startMs := args.StartMs
			if startMs <= 0 {
				mins := clampInt(args.Minutes, 60, 1, 10080)
				startMs = endMs - int64(mins)*60*1000
			}
			if startMs > endMs {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "startMs must be <= endMs")
			}

			// Pick a sensible downsampling interval when window is long.
			windowSec := max((endMs-startMs)/1000, 1)
			intervalSec := 0
			if windowSec > int64(maxPts) {
				intervalSec = int(windowSec / int64(maxPts))
				if intervalSec < 1 {
					intervalSec = 1
				}
			}

			cfg := s.cfg()
			tagMeta := make(map[string]domain.Tag, len(cfg.Tags))
			for _, t := range cfg.Tags {
				tagMeta[t.ID] = t
			}

			usedSource := storage.LocalSQLiteSinkID
			var remote map[string][]storage.HistoryPoint
			if s.storageMgr != nil {
				qTags := make([]storage.QueryTag, 0, len(tagIDs))
				for _, id := range tagIDs {
					if t, ok := tagMeta[id]; ok {
						qTags = append(qTags, storage.QueryTag{ID: t.ID, Name: t.Name, ChannelID: t.ChannelID})
					}
				}
				if pts, src, err := s.storageMgr.QueryHistory(ctx, strings.TrimSpace(args.SinkID), qTags, startMs, endMs, intervalSec); err == nil {
					if src != "" {
						usedSource = src
					}
					if pts != nil {
						remote = pts
					}
				} else if strings.TrimSpace(args.SinkID) != "" {
					return mcp.ErrorResult("TSDB query failed: " + err.Error()), nil
				}
			}

			series := make([]map[string]any, 0, len(tagIDs))
			for _, id := range tagIDs {
				var data []map[string]any
				var statPts []historyPoint

				if remote != nil {
					rPts := remote[id]
					if len(rPts) > maxPts {
						rPts = rPts[len(rPts)-maxPts:]
					}
					data = make([]map[string]any, 0, len(rPts))
					statPts = make([]historyPoint, 0, len(rPts))
					for _, pt := range rPts {
						data = append(data, map[string]any{
							"t":   time.UnixMilli(pt.TS).UTC().Format(time.RFC3339),
							"avg": pt.Value,
							"min": pt.Min,
							"max": pt.Max,
							"n":   max(pt.Count, 1),
						})
						statPts = append(statPts, historyPoint{TS: pt.TS, Value: pt.Value})
					}
				} else {
					localPts := s.historyStore.query([]string{id}, startMs, endMs)[id]
					statPts = localPts
					if len(localPts) > maxPts && intervalSec > 0 {
						data = downsampleLocalPoints(localPts, int64(intervalSec)*1000)
						if len(data) > maxPts {
							data = data[len(data)-maxPts:]
						}
					} else {
						if len(localPts) > maxPts {
							localPts = localPts[len(localPts)-maxPts:]
						}
						data = make([]map[string]any, 0, len(localPts))
						for _, pt := range localPts {
							data = append(data, map[string]any{
								"t":   time.UnixMilli(pt.TS).UTC().Format(time.RFC3339),
								"avg": pt.Value,
								"min": pt.Value,
								"max": pt.Value,
								"n":   1,
							})
						}
					}
				}

				stats := historyStats(statPts)
				if len(statPts) > 0 {
					stats["latest"] = statPts[len(statPts)-1].Value
					stats["latestTs"] = statPts[len(statPts)-1].TS
				}
				entry := map[string]any{
					"tagId":  id,
					"points": data,
					"stats":  stats,
				}
				if t, ok := tagMeta[id]; ok {
					entry["name"] = t.Name
					entry["unit"] = t.Unit
				}
				series = append(series, entry)
			}

			return mcp.JSONResult(map[string]any{
				"source":      usedSource,
				"startMs":     startMs,
				"endMs":       endMs,
				"intervalSec": intervalSec,
				"series":      series,
			}), nil
		},
	})

	// 6. list_alarms
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "list_alarms",
			Description: "List active alarms and/or recent alarm history, along with configured alarm rule count.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{"type": "string", "enum": []string{"active", "history", "both"}, "description": "Which alarm set to return (default 'both')"},
					"tagId": map[string]any{"type": "string", "description": "Optional tag ID filter"},
					"state": map[string]any{"type": "string", "description": "Optional event state filter ('Active' or 'Cleared')"},
					"limit": map[string]any{"type": "integer", "description": "Maximum history events to return (default 50, max 200)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "List Alarms", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(ctx context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				Scope string `json:"scope"`
				TagID string `json:"tagId"`
				State string `json:"state"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &args)
			scope := strings.ToLower(strings.TrimSpace(args.Scope))
			if scope == "" {
				scope = "both"
			}
			limit := clampInt(args.Limit, 50, 1, 200)
			tagFilter := strings.TrimSpace(args.TagID)
			stateFilter := strings.TrimSpace(args.State)

			res := map[string]any{
				"ruleCount": len(s.alarms.rulesSnapshot()),
			}
			if scope == "active" || scope == "both" {
				s.alarms.mu.RLock()
				active := make([]alarmEvent, 0, len(s.alarms.active))
				for _, ev := range s.alarms.active {
					if tagFilter != "" && ev.TagID != tagFilter {
						continue
					}
					active = append(active, ev)
				}
				s.alarms.mu.RUnlock()
				sortAlarmEventsNewestFirst(active)
				res["activeCount"] = len(active)
				res["active"] = active
			}
			if scope == "history" || scope == "both" {
				var events []alarmEvent
				total := 0
				if s.alarms.state != nil {
					if qEvents, qTotal, err := s.alarms.state.queryAlarmHistoryFiltered(ctx, alarmHistoryFilter{
						TagID: tagFilter, State: stateFilter, Limit: limit, Offset: 0,
					}); err == nil {
						events = qEvents
						total = qTotal
					}
				}
				if events == nil {
					s.alarms.mu.RLock()
					all := append([]alarmEvent(nil), s.alarms.history...)
					s.alarms.mu.RUnlock()
					events = make([]alarmEvent, 0, min(limit, len(all)))
					for _, ev := range all {
						if tagFilter != "" && ev.TagID != tagFilter {
							continue
						}
						if stateFilter != "" && !strings.EqualFold(ev.State, stateFilter) {
							continue
						}
						total++
						if len(events) < limit {
							events = append(events, ev)
						}
					}
				}
				res["historyTotal"] = total
				res["history"] = events
			}
			return mcp.JSONResult(res), nil
		},
	})

	// 7. get_device_shadow
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "get_device_shadow",
			Description: "Inspect device shadow state comparing reported PLC values against desired setpoints, including pending (unconverged) items.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"onlyPending": map[string]any{"type": "boolean", "description": "Return only tags with unconverged desired vs reported values"},
					"tagId":       map[string]any{"type": "string", "description": "Optional single tag ID filter"},
					"limit":       map[string]any{"type": "integer", "description": "Maximum shadow entries returned (default 100, max 200)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Get Device Shadow", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				OnlyPending bool   `json:"onlyPending"`
				TagID       string `json:"tagId"`
				Limit       int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &args)
			limit := clampInt(args.Limit, 100, 1, 200)
			all := s.shadowSnapshot()
			filtered := make([]map[string]any, 0, min(len(all), limit))
			total := 0
			for _, item := range all {
				if args.TagID != "" && stringValue(item["tagId"]) != args.TagID {
					continue
				}
				if args.OnlyPending {
					pending, _ := item["pending"].(bool)
					if !pending {
						continue
					}
				}
				total++
				if len(filtered) < limit {
					filtered = append(filtered, item)
				}
			}
			pendingCount := 0
			if s.shadowStore != nil {
				pendingCount = s.shadowStore.PendingCount()
			}
			return mcp.JSONResult(map[string]any{
				"pendingCount": pendingCount,
				"total":        total,
				"returned":     len(filtered),
				"shadows":      filtered,
			}), nil
		},
	})

	// 8. list_databases
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "list_databases",
			Description: "List configured time-series database sinks (SQLite, TDengine, InfluxDB v2, IoTDB) with redacted parameters, routing rules, primary reader status, and outbox metrics.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Annotations: &mcp.ToolAnnotations{Title: "List Databases", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, _ json.RawMessage) (mcp.ToolCallResult, error) {
			return mcp.JSONResult(s.buildRedactedDatabasesSummary()), nil
		},
	})

	// 9. list_device_templates
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "list_device_templates",
			Description: "Browse built-in industrial device profiles and custom tag table templates. Supports optional filtering by protocol or category.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"protocol":    map[string]any{"type": "string", "description": "Filter by protocol name (e.g. 'Modbus TCP', 'Siemens S7', 'OPC UA')"},
					"category":    map[string]any{"type": "string", "description": "Filter by equipment category"},
					"includeTags": map[string]any{"type": "boolean", "description": "Include full tag definitions in each template (default false to keep output compact)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "List Device Templates", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				Protocol    string `json:"protocol"`
				Category    string `json:"category"`
				IncludeTags bool   `json:"includeTags"`
			}
			_ = json.Unmarshal(raw, &args)
			items := s.buildTemplateSummaries(args.Protocol, args.Category, args.IncludeTags)
			return mcp.JSONResult(map[string]any{
				"total":     len(items),
				"templates": items,
			}), nil
		},
	})

	// 10. query_database_readonly (engineerOnly, reusing 4-layer read-only SQL guard)
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "query_database_readonly",
			Description: "Execute a strictly read-only SQL/Flux analytics query against a configured TSDB sink (protected by the 4-layer read-only query guard, row cap, and timeout).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"sinkId", "query"},
				"properties": map[string]any{
					"sinkId":  map[string]any{"type": "string", "description": "Target database sink ID (e.g. 'local-sqlite' or external sink ID from list_databases)"},
					"query":   map[string]any{"type": "string", "description": "Read-only SELECT/SHOW/DESCRIBE/EXPLAIN (or Flux) query"},
					"maxRows": map[string]any{"type": "integer", "description": "Maximum rows to return (default 100, max 500)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Query Database (Read-Only)", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleEngineer,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			if s.storageMgr == nil {
				return mcp.ErrorResult("storage manager unavailable"), nil
			}
			var args struct {
				SinkID  string `json:"sinkId"`
				Query   string `json:"query"`
				MaxRows int    `json:"maxRows"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			sinkID := strings.TrimSpace(args.SinkID)
			query := strings.TrimSpace(args.Query)
			if sinkID == "" || query == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "sinkId and query are required")
			}
			maxRows := clampInt(args.MaxRows, 100, 1, 500)
			snippet := query
			if len(snippet) > 200 {
				snippet = snippet[:200] + "…"
			}
			res, err := s.storageMgr.QueryReadOnly(ctx, sinkID, query, maxRows)
			if err != nil {
				s.recordMCPAudit(ctx, caller, "mcp.tool.query_database_readonly", sinkID, map[string]any{"ok": false, "query": snippet, "error": err.Error()})
				return mcp.ErrorResult(err.Error()), nil
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.query_database_readonly", sinkID, map[string]any{
				"ok": true, "query": snippet, "rows": res.RowCount, "durationMs": res.DurationMs, "truncated": res.Truncated,
			})
			return mcp.JSONResult(res), nil
		},
	})
}

// --- B. Diagnostic / Troubleshooting Tools (3 tools, read-only) ---

func (s *Server) registerMCPDiagnosticTools(srv *mcp.Server) {
	// 11. get_channel_frames
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "get_channel_frames",
			Description: "Fetch recent TX/RX communication frames or plaintext protocol traces (SQL / HTTP / OPC UA) for a channel to diagnose disconnects or protocol errors.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channelId"},
				"properties": map[string]any{
					"channelId": map[string]any{"type": "string", "description": "Target channel ID"},
					"limit":     map[string]any{"type": "integer", "description": "Max frames to return (default 20, max 50)"},
					"dir":       map[string]any{"type": "string", "enum": []string{"TX", "RX"}, "description": "Optional direction filter"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Get Channel Frames", ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleOperator,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				ChannelID string `json:"channelId"`
				Limit     int    `json:"limit"`
				Dir       string `json:"dir"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			chID := strings.TrimSpace(args.ChannelID)
			if chID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "channelId is required")
			}
			limit := clampInt(args.Limit, 20, 1, 50)
			dir := strings.ToUpper(strings.TrimSpace(args.Dir))
			if dir != "TX" && dir != "RX" {
				dir = ""
			}
			frames := acquisition.Frames(chID, limit, dir)
			out := make([]map[string]any, 0, len(frames))
			for _, f := range frames {
				row := map[string]any{
					"ts":    f.TS,
					"dir":   f.Dir,
					"bytes": f.Bytes,
					"hex":   f.Hex,
				}
				if f.Note != "" {
					row["note"] = f.Note
				}
				if decoded := decodePrintableHex(f.Hex); decoded != "" {
					row["text"] = decoded
				}
				out = append(out, row)
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.get_channel_frames", chID, map[string]any{"count": len(out), "dir": dir})
			return mcp.JSONResult(map[string]any{
				"channelId": chID,
				"count":     len(out),
				"frames":    out,
			}), nil
		},
	})

	// 12. test_channel_connection
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "test_channel_connection",
			Description: "Actively probe a configured channel's network and protocol connectivity, returning reachability, RTT in milliseconds, and diagnostic error details.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channelId"},
				"properties": map[string]any{
					"channelId": map[string]any{"type": "string", "description": "Target channel ID to test"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Test Channel Connection", ReadOnlyHint: mcp.BoolPtr(true), OpenWorldHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleEngineer,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				ChannelID string `json:"channelId"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			chID := strings.TrimSpace(args.ChannelID)
			if chID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "channelId is required")
			}
			probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			rtt, status, err := s.engine.TestChannel(probeCtx, chID)
			ms := rtt.Milliseconds()
			if err != nil {
				s.recordMCPAudit(ctx, caller, "mcp.tool.test_channel_connection", chID, map[string]any{"ok": false, "rttMs": ms, "error": err.Error()})
				return mcp.JSONResult(map[string]any{
					"ok":        false,
					"channelId": chID,
					"state":     status.State,
					"rttMs":     ms,
					"error":     err.Error(),
				}), nil
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.test_channel_connection", chID, map[string]any{"ok": true, "rttMs": ms})
			return mcp.JSONResult(map[string]any{
				"ok":        true,
				"channelId": chID,
				"state":     "online",
				"rttMs":     ms,
			}), nil
		},
	})

	// 13. browse_opcua_nodes
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "browse_opcua_nodes",
			Description: "Lazy-browse child nodes under an OPC UA parent node (default Objects folder 'i=85') on an OPC UA channel, returning NodeId, BrowseName, DataType, Writable flag, and optional live sample values.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channelId"},
				"properties": map[string]any{
					"channelId":     map[string]any{"type": "string", "description": "Target OPC UA channel ID"},
					"nodeId":        map[string]any{"type": "string", "description": "Parent OPC UA NodeId (default 'i=85')"},
					"maxNodes":      map[string]any{"type": "integer", "description": "Max child nodes returned (default 50, max 200)"},
					"includeValues": map[string]any{"type": "boolean", "description": "Read current value for Variable nodes (default true)"},
					"filter":        map[string]any{"type": "string", "description": "Optional substring filter on node name"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Browse OPC UA Nodes", ReadOnlyHint: mcp.BoolPtr(true), OpenWorldHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleEngineer,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			var args struct {
				ChannelID     string `json:"channelId"`
				NodeID        string `json:"nodeId"`
				MaxNodes      int    `json:"maxNodes"`
				IncludeValues *bool  `json:"includeValues"`
				Filter        string `json:"filter"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			chID := strings.TrimSpace(args.ChannelID)
			if chID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "channelId is required")
			}
			var target *acquisition.Channel
			for _, ch := range s.cfg().Channels {
				if ch.ID == chID {
					if ch.Protocol != acquisition.ProtocolOPCUA {
						return mcp.ErrorResult("channel protocol is not OPC UA: " + ch.Protocol), nil
					}
					copied := make(map[string]any, len(ch.Params))
					for k, v := range ch.Params {
						copied[k] = v
					}
					target = &acquisition.Channel{
						ID:             ch.ID,
						Protocol:       ch.Protocol,
						Host:           ch.Host,
						Port:           ch.Port,
						Enabled:        ch.Enabled,
						PollIntervalMs: ch.PollIntervalMs,
						Params:         copied,
					}
					break
				}
			}
			if target == nil {
				return mcp.ErrorResult("channel not found: " + chID), nil
			}
			includeVals := true
			if args.IncludeValues != nil {
				includeVals = *args.IncludeValues
			}
			browseCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			res, err := acquisition.BrowseOPCUANodes(browseCtx, *target, acquisition.OPCUABrowseRequest{
				NodeID:        strings.TrimSpace(args.NodeID),
				MaxNodes:      clampInt(args.MaxNodes, 50, 1, 200),
				IncludeValues: includeVals,
				Filter:        strings.TrimSpace(args.Filter),
			})
			if err != nil {
				s.recordMCPAudit(ctx, caller, "mcp.tool.browse_opcua_nodes", chID, map[string]any{"ok": false, "nodeId": args.NodeID, "error": err.Error()})
				return mcp.ErrorResult("OPC UA browse failed: " + err.Error()), nil
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.browse_opcua_nodes", chID, map[string]any{"ok": true, "parentNodeId": res.ParentNodeID, "returned": res.TotalReturned})
			return mcp.JSONResult(res), nil
		},
	})
}

// --- C. Controlled Write Tools (3 tools — hidden & hard-rejected unless mcp.allowWriteTools=true) ---

func (s *Server) registerMCPWriteTools(srv *mcp.Server) {
	// 14. ack_alarm
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "ack_alarm",
			Description: "Acknowledge an active or historical alarm event with an audit note. Requires MCP write tools enabled and operator+ role.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"eventId"},
				"properties": map[string]any{
					"eventId": map[string]any{"type": "string", "description": "Alarm event ID from list_alarms"},
					"note":    map[string]any{"type": "string", "description": "Optional acknowledgement remark"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Acknowledge Alarm", ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(true)},
		},
		MinRole: auth.RoleOperator,
		IsWrite: true,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			if !s.mcpConfig().AllowWriteTools {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeForbidden, "MCP write tools are disabled")
			}
			var args struct {
				EventID string `json:"eventId"`
				Note    string `json:"note"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			eventID := strings.TrimSpace(args.EventID)
			if eventID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "eventId is required")
			}
			who := "mcp:" + caller.Username
			ackInfo := map[string]any{"user": who, "ts": time.Now().UnixMilli(), "note": strings.TrimSpace(args.Note)}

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
				for ruleID, ev := range s.alarms.active {
					if ev.ID == eventID {
						ev.Ack = result.Ack
						s.alarms.active[ruleID] = ev
					}
				}
			}
			s.alarms.mu.Unlock()

			if result == nil && s.alarms.state != nil {
				if stored, found, err := s.alarms.state.getAlarmEvent(ctx, eventID); err == nil && found {
					stored.Ack = ackInfo
					s.alarms.state.saveAlarmEvent(stored)
					result = &stored
				}
			}
			if result == nil {
				return mcp.ErrorResult("alarm event not found: " + eventID), nil
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.ack_alarm", eventID, map[string]any{"tagId": result.TagID, "note": strings.TrimSpace(args.Note)})
			return mcp.JSONResult(map[string]any{"ok": true, "event": result}), nil
		},
	})

	// 15. write_tag_value
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "write_tag_value",
			Description: "Write a setpoint value to an industrial tag. Strictly protected by triple guardrails: MCP write switch, optional channel/tag allowlist, and hard engMin/engMax engineering bounds.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"tagId", "value"},
				"properties": map[string]any{
					"tagId": map[string]any{"type": "string", "description": "Target tag ID"},
					"value": map[string]any{"description": "Value to write (number, boolean, or string)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Write Tag Value", ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(false)},
		},
		MinRole: auth.RoleOperator,
		IsWrite: true,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			mcpCfg := s.mcpConfig()
			if !mcpCfg.AllowWriteTools {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeForbidden, "MCP write tools are disabled")
			}
			var args struct {
				TagID string          `json:"tagId"`
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			tagID := strings.TrimSpace(args.TagID)
			if tagID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "tagId is required")
			}
			val, err := decodeWriteValue(args.Value)
			if err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, err.Error())
			}

			var targetTag *domain.Tag
			for _, t := range s.cfg().Tags {
				if t.ID == tagID {
					cp := t
					targetTag = &cp
					break
				}
			}
			if targetTag == nil {
				return mcp.ErrorResult("tag not found: " + tagID), nil
			}

			// Guardrail 2: Channel/Tag allowlist (enforced when any allowlist entry is configured).
			if len(mcpCfg.WritableTagIDs) > 0 || len(mcpCfg.WritableChannelIDs) > 0 {
				allowed := false
				for _, id := range mcpCfg.WritableTagIDs {
					if id == targetTag.ID {
						allowed = true
						break
					}
				}
				if !allowed {
					for _, chID := range mcpCfg.WritableChannelIDs {
						if chID == targetTag.ChannelID {
							allowed = true
							break
						}
					}
				}
				if !allowed {
					s.recordMCPAudit(ctx, caller, "mcp.tool.write_tag_value.blocked", tagID, map[string]any{"reason": "not_in_allowlist", "channelId": targetTag.ChannelID})
					return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeForbidden, fmt.Sprintf("tag %q (channel %q) is not in MCP writable allowlist", tagID, targetTag.ChannelID))
				}
			}

			// Guardrail 3: Hard engineering range bounds check.
			if mcpCfg.RequireEngBounds && val.Number != nil {
				num := *val.Number
				if targetTag.EngMin != nil && num < *targetTag.EngMin {
					s.recordMCPAudit(ctx, caller, "mcp.tool.write_tag_value.blocked", tagID, map[string]any{"reason": "below_eng_min", "value": num, "engMin": *targetTag.EngMin})
					return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, fmt.Sprintf("value %v is below tag engMin (%v)", num, *targetTag.EngMin))
				}
				if targetTag.EngMax != nil && num > *targetTag.EngMax {
					s.recordMCPAudit(ctx, caller, "mcp.tool.write_tag_value.blocked", tagID, map[string]any{"reason": "above_eng_max", "value": num, "engMax": *targetTag.EngMax})
					return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, fmt.Sprintf("value %v exceeds tag engMax (%v)", num, *targetTag.EngMax))
				}
			}

			writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			who := "mcp:" + caller.Username
			if err := s.engine.Write(writeCtx, tagID, val); err != nil {
				s.recordWriteBy(who, tagID, val, err)
				return mcp.ErrorResult("device write failed: " + err.Error()), nil
			}
			s.recordWriteBy(who, tagID, val, nil)
			if s.shadowStore != nil {
				s.shadowStore.SetDesired(tagID, wireValue(val), who)
				s.scheduleShadowPublish()
			}
			return mcp.JSONResult(map[string]any{
				"ok":    true,
				"tagId": tagID,
				"name":  targetTag.Name,
				"value": wireValue(val),
				"actor": who,
			}), nil
		},
	})

	// 16. apply_device_template
	srv.RegisterTool(mcp.ToolDef{
		Spec: mcp.ToolSpec{
			Name:        "apply_device_template",
			Description: "Instantiate a device template to atomically create a new channel with tags ('create_channel') or append tags to an existing channel ('append_tags'). Requires MCP write tools enabled and engineer role.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"templateId"},
				"properties": map[string]any{
					"templateId":     map[string]any{"type": "string", "description": "Template ID from list_device_templates"},
					"mode":           map[string]any{"type": "string", "enum": []string{"create_channel", "append_tags"}},
					"channelId":      map[string]any{"type": "string", "description": "Existing channel ID (required for append_tags)"},
					"channelName":    map[string]any{"type": "string", "description": "New channel name (required for create_channel)"},
					"host":           map[string]any{"type": "string", "description": "Target device IP/hostname (required for create_channel)"},
					"port":           map[string]any{"type": "integer", "description": "Target port (defaults to template defaultPort)"},
					"pollIntervalMs": map[string]any{"type": "integer", "description": "Polling interval ms"},
					"tagPrefix":      map[string]any{"type": "string", "description": "Optional tag name prefix"},
					"vars":           map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Template placeholder variables (e.g. db, prefix)"},
					"addressOffset":  map[string]any{"type": "integer", "description": "Register address offset"},
					"skipDuplicates": map[string]any{"type": "boolean", "description": "Skip duplicate addresses on append_tags (default true)"},
				},
			},
			Annotations: &mcp.ToolAnnotations{Title: "Apply Device Template", ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false)},
		},
		MinRole: auth.RoleEngineer,
		IsWrite: true,
		Handler: func(ctx context.Context, caller mcp.Caller, raw json.RawMessage) (mcp.ToolCallResult, error) {
			if !s.mcpConfig().AllowWriteTools {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeForbidden, "MCP write tools are disabled")
			}
			var args struct {
				TemplateID     string            `json:"templateId"`
				Mode           string            `json:"mode"`
				ChannelID      string            `json:"channelId"`
				ChannelName    string            `json:"channelName"`
				Host           string            `json:"host"`
				Port           int               `json:"port"`
				PollIntervalMs int               `json:"pollIntervalMs"`
				Enabled        *bool             `json:"enabled"`
				TagPrefix      string            `json:"tagPrefix"`
				Vars           map[string]string `json:"vars"`
				AddressOffset  int               `json:"addressOffset"`
				SkipDuplicates *bool             `json:"skipDuplicates"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "invalid arguments: "+err.Error())
			}
			tplID := strings.TrimSpace(args.TemplateID)
			if tplID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "templateId is required")
			}
			var targetTpl *DeviceTemplate
			for _, item := range s.allTemplatesSnapshot() {
				if item.ID == tplID {
					c := cloneTemplate(item)
					targetTpl = &c
					break
				}
			}
			if targetTpl == nil {
				return mcp.ErrorResult("template not found: " + tplID), nil
			}
			mode := strings.ToLower(strings.TrimSpace(args.Mode))
			if mode == "" {
				if strings.TrimSpace(args.ChannelID) != "" {
					mode = "append_tags"
				} else {
					mode = "create_channel"
				}
			}
			if mode != "create_channel" && mode != "append_tags" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "mode must be create_channel or append_tags")
			}

			buildTags := func(channelID, prefix string) ([]domain.Tag, error) {
				prefix = strings.TrimSpace(prefix)
				out := make([]domain.Tag, 0, len(targetTpl.Tags))
				for _, item := range targetTpl.Tags {
					addr, err := instantiateTemplateAddress(targetTpl.Protocol, item.Address, args.Vars, args.AddressOffset)
					if err != nil {
						return nil, err
					}
					tagName := item.Key
					if prefix != "" {
						tagName = prefix + "." + item.Key
					}
					var engMin, engMax *float64
					if item.EngMin != nil {
						v := *item.EngMin
						engMin = &v
					}
					if item.EngMax != nil {
						v := *item.EngMax
						engMax = &v
					}
					scale := item.Scale
					if scale == 0 {
						scale = 1
					}
					out = append(out, domain.Tag{
						ID:          newID("tag-"),
						ChannelID:   channelID,
						Name:        tagName,
						Address:     addr,
						DataType:    item.DataType,
						Unit:        item.Unit,
						Scale:       scale,
						Offset:      item.Offset,
						EngMin:      engMin,
						EngMax:      engMax,
						Description: item.Description,
					})
				}
				return out, nil
			}

			if mode == "create_channel" {
				chName := strings.TrimSpace(args.ChannelName)
				host := strings.TrimSpace(args.Host)
				port := args.Port
				if port <= 0 {
					port = targetTpl.DefaultPort
				}
				if chName == "" || host == "" || port < 1 || port > 65535 {
					return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "channelName, host and valid port (1..65535) are required")
				}
				pollMs := args.PollIntervalMs
				if pollMs < 50 {
					pollMs = targetTpl.PollIntervalMs
				}
				if pollMs < 50 {
					pollMs = 1000
				}
				enabled := true
				if args.Enabled != nil {
					enabled = *args.Enabled
				}
				mergedParams := make(map[string]any, len(targetTpl.DefaultParams)+1)
				for k, v := range targetTpl.DefaultParams {
					mergedParams[k] = v
				}
				if targetTpl.Protocol == acquisition.ProtocolOPCUA {
					if ep, _ := mergedParams["endpointUrl"].(string); strings.TrimSpace(ep) == "" {
						mergedParams["endpointUrl"] = fmt.Sprintf("opc.tcp://%s:%d", host, port)
					}
				}
				chID := newID("channel-")
				prefix := strings.TrimSpace(args.TagPrefix)
				if prefix == "" {
					prefix = chName
				}
				tagsToCreate, err := buildTags(chID, prefix)
				if err != nil {
					return mcp.ErrorResult(err.Error()), nil
				}
				newChannel := domain.Channel{
					ID: chID, Name: chName, Protocol: targetTpl.Protocol,
					Host: host, Port: port, Enabled: enabled,
					PollIntervalMs: pollMs, Params: mergedParams,
				}
				s.configMu.Lock()
				dupName := false
				persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
					for _, existing := range cfg.Channels {
						if strings.EqualFold(existing.Name, chName) {
							dupName = true
							return false
						}
					}
					cfg.Channels = append(cfg.Channels, newChannel)
					cfg.Tags = append(cfg.Tags, tagsToCreate...)
					return true
				})
				s.configMu.Unlock()
				if dupName {
					return mcp.ErrorResult("channel name already exists: " + chName), nil
				}
				if persistErr != nil {
					return mcp.ErrorResult(persistErr.Error()), nil
				}
				s.recordMCPAudit(ctx, caller, "mcp.tool.apply_device_template", chID, map[string]any{"templateId": tplID, "mode": mode, "created": len(tagsToCreate)})
				return mcp.JSONResult(map[string]any{
					"ok":           true,
					"mode":         mode,
					"channel":      redactChannel(newChannel),
					"createdCount": len(tagsToCreate),
				}), nil
			}

			// append_tags
			chID := strings.TrimSpace(args.ChannelID)
			if chID == "" {
				return mcp.ToolCallResult{}, mcp.NewRPCError(mcp.CodeInvalidParams, "channelId is required for append_tags")
			}
			skipDup := true
			if args.SkipDuplicates != nil {
				skipDup = *args.SkipDuplicates
			}
			s.configMu.Lock()
			var targetCh *domain.Channel
			for i := range s.cfg().Channels {
				if s.cfg().Channels[i].ID == chID {
					c := s.cfg().Channels[i]
					targetCh = &c
					break
				}
			}
			if targetCh == nil {
				s.configMu.Unlock()
				return mcp.ErrorResult("channel not found: " + chID), nil
			}
			if !strings.EqualFold(targetCh.Protocol, targetTpl.Protocol) {
				s.configMu.Unlock()
				return mcp.ErrorResult(fmt.Sprintf("template protocol (%s) does not match channel protocol (%s)", targetTpl.Protocol, targetCh.Protocol)), nil
			}
			prefix := strings.TrimSpace(args.TagPrefix)
			if prefix == "" {
				prefix = targetCh.Name
			}
			candidates, err := buildTags(chID, prefix)
			if err != nil {
				s.configMu.Unlock()
				return mcp.ErrorResult(err.Error()), nil
			}
			created := make([]domain.Tag, 0, len(candidates))
			skippedAddrs := make([]string, 0)
			persistErr := s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
				existingAddr := make(map[string]bool, len(cfg.Tags))
				if skipDup {
					for _, t := range cfg.Tags {
						if t.ChannelID == chID {
							existingAddr[strings.TrimSpace(t.Address)] = true
						}
					}
				}
				for _, tag := range candidates {
					if skipDup && existingAddr[tag.Address] {
						skippedAddrs = append(skippedAddrs, tag.Address)
						continue
					}
					existingAddr[tag.Address] = true
					cfg.Tags = append(cfg.Tags, tag)
					created = append(created, tag)
				}
				return len(created) > 0
			})
			s.configMu.Unlock()
			if persistErr != nil {
				return mcp.ErrorResult(persistErr.Error()), nil
			}
			s.recordMCPAudit(ctx, caller, "mcp.tool.apply_device_template", chID, map[string]any{"templateId": tplID, "mode": mode, "created": len(created), "skipped": len(skippedAddrs)})
			return mcp.JSONResult(map[string]any{
				"ok":           true,
				"mode":         mode,
				"channelId":    chID,
				"createdCount": len(created),
				"skipped":      len(skippedAddrs),
			}), nil
		},
	})
}

// --- Resources & Resource Templates (5 primitives) ---

func (s *Server) registerMCPResources(srv *mcp.Server) {
	srv.RegisterResource(mcp.ResourceDef{
		Spec: mcp.ResourceSpec{
			URI:         "factorybridge://overview",
			Name:        "Gateway Overview",
			Description: "Real-time gateway health, channel counts, alarm counts, and storage status JSON snapshot.",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, uri string) (mcp.ResourceContent, error) {
			return jsonResource(uri, s.buildGatewayOverview())
		},
	})

	srv.RegisterResource(mcp.ResourceDef{
		Spec: mcp.ResourceSpec{
			URI:         "factorybridge://channels",
			Name:        "Channels Topology",
			Description: "Redacted industrial acquisition channels topology with live state and poll cycle stats.",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, uri string) (mcp.ResourceContent, error) {
			return jsonResource(uri, map[string]any{
				"channels": s.buildRedactedChannelSummaries("", "", ""),
			})
		},
	})

	srv.RegisterResource(mcp.ResourceDef{
		Spec: mcp.ResourceSpec{
			URI:         "factorybridge://alarms/active",
			Name:        "Active Alarms",
			Description: "All currently active un-cleared industrial alarm events.",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, uri string) (mcp.ResourceContent, error) {
			s.alarms.mu.RLock()
			active := make([]alarmEvent, 0, len(s.alarms.active))
			for _, ev := range s.alarms.active {
				active = append(active, ev)
			}
			s.alarms.mu.RUnlock()
			sortAlarmEventsNewestFirst(active)
			return jsonResource(uri, map[string]any{
				"count":  len(active),
				"active": active,
			})
		},
	})

	srv.RegisterResource(mcp.ResourceDef{
		Spec: mcp.ResourceSpec{
			URI:         "factorybridge://templates",
			Name:        "Device Template Catalog",
			Description: "Built-in industrial device profiles and custom tag table templates.",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, uri string) (mcp.ResourceContent, error) {
			return jsonResource(uri, map[string]any{
				"templates": s.buildTemplateSummaries("", "", false),
			})
		},
	})

	srv.RegisterResourceTemplate(mcp.ResourceTemplateDef{
		Spec: mcp.ResourceTemplateSpec{
			URITemplate: "factorybridge://channels/{channelId}/snapshot",
			Name:        "Channel Live Snapshot",
			Description: "Redacted configuration summary plus live values for all tags in a specific channel.",
			MimeType:    "application/json",
		},
		MinRole: auth.RoleViewer,
		Match: func(uri string) (string, bool) {
			const prefix = "factorybridge://channels/"
			const suffix = "/snapshot"
			if strings.HasPrefix(uri, prefix) && strings.HasSuffix(uri, suffix) {
				id := strings.TrimSuffix(strings.TrimPrefix(uri, prefix), suffix)
				if id != "" && !strings.Contains(id, "/") {
					return id, true
				}
			}
			return "", false
		},
		Handler: func(_ context.Context, _ mcp.Caller, uri, channelID string) (mcp.ResourceContent, error) {
			cfg := s.cfg()
			var found *domain.Channel
			for i := range cfg.Channels {
				if cfg.Channels[i].ID == channelID {
					cp := cfg.Channels[i]
					found = &cp
					break
				}
			}
			if found == nil {
				return mcp.ResourceContent{}, mcp.NewRPCError(mcp.CodeNotFound, "channel not found: "+channelID)
			}
			snap := s.snapshotMap()
			tags := make([]map[string]any, 0)
			for _, t := range cfg.Tags {
				if t.ChannelID != channelID {
					continue
				}
				row := map[string]any{
					"id": t.ID, "name": t.Name, "address": t.Address,
					"dataType": t.DataType, "unit": t.Unit,
				}
				if sample, ok := snap[t.ID]; ok {
					row["value"] = wireValue(sample.Value)
					row["quality"] = sample.Quality
					row["ts"] = sample.SampledAt
				}
				tags = append(tags, row)
			}
			return jsonResource(uri, map[string]any{
				"channel": redactChannel(*found),
				"tags":    tags,
			})
		},
	})
}

// --- Prompts (3 industrial AI workflows) ---

func (s *Server) registerMCPPrompts(srv *mcp.Server) {
	srv.RegisterPrompt(mcp.PromptDef{
		Spec: mcp.PromptSpec{
			Name:        "shift_health_report",
			Description: "Generate a shift handover industrial health & alarm inspection brief for this gateway.",
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, _ map[string]string) (mcp.PromptResult, error) {
			return mcp.PromptResult{
				Description: "Industrial shift handover health inspection workflow",
				Messages: []mcp.PromptMessage{
					{
						Role: "user",
						Content: mcp.ContentItem{
							Type: "text",
							Text: "Please generate a concise shift health report for FactoryBridge:\n" +
								"1. Call `get_gateway_health` to check uptime, channel online ratio, acquisition latency, and TSDB storage backlog.\n" +
								"2. Call `list_channels` to identify any offline, error, or slow channels.\n" +
								"3. Call `list_alarms` (scope='both', limit=20) to highlight active unacknowledged alarms and frequent triggers.\n" +
								"4. Call `list_databases` to verify external TSDB sink health.\n" +
								"Summarize findings into: (a) Overall Status, (b) Critical Attention Items, (c) Recommended Next Actions.",
						},
					},
				},
			}, nil
		},
	})

	srv.RegisterPrompt(mcp.PromptDef{
		Spec: mcp.PromptSpec{
			Name:        "diagnose_channel_offline",
			Description: "Step-by-step root-cause diagnosis for an offline or unhealthy PLC/device channel.",
			Arguments: []mcp.PromptArgument{
				{Name: "channelId", Description: "ID of the channel to diagnose", Required: true},
			},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, args map[string]string) (mcp.PromptResult, error) {
			chID := strings.TrimSpace(args["channelId"])
			return mcp.PromptResult{
				Description: "4-step communication failure diagnosis for channel " + chID,
				Messages: []mcp.PromptMessage{
					{
						Role: "user",
						Content: mcp.ContentItem{
							Type: "text",
							Text: fmt.Sprintf("Diagnose why channel `%s` is offline or returning bad quality:\n"+
								"1. Call `list_channels` (search='%s') to inspect protocol, host/port, poll interval, and last error.\n"+
								"2. If your role permits, call `test_channel_connection` (channelId='%s') to verify TCP/protocol handshake and RTT.\n"+
								"3. If your role permits, call `get_channel_frames` (channelId='%s', limit=20) to inspect recent TX/RX frames or plaintext protocol errors.\n"+
								"4. Call `read_live_values` (channelId='%s') and `list_alarms` to correlate impact.\n"+
								"Conclude with the most likely root cause (network, protocol config, PLC state, credentials) and concrete remediation steps.",
								chID, chID, chID, chID, chID),
						},
					},
				},
			}, nil
		},
	})

	srv.RegisterPrompt(mcp.PromptDef{
		Spec: mcp.PromptSpec{
			Name:        "analyze_tag_anomaly",
			Description: "Investigate abnormal telemetry readings or drift on a specific industrial tag.",
			Arguments: []mcp.PromptArgument{
				{Name: "tagId", Description: "ID of the tag to investigate", Required: true},
				{Name: "windowMinutes", Description: "Historical lookback window in minutes (default 60)", Required: false},
			},
		},
		MinRole: auth.RoleViewer,
		Handler: func(_ context.Context, _ mcp.Caller, args map[string]string) (mcp.PromptResult, error) {
			tagID := strings.TrimSpace(args["tagId"])
			win := strings.TrimSpace(args["windowMinutes"])
			if win == "" {
				win = "60"
			}
			return mcp.PromptResult{
				Description: fmt.Sprintf("Telemetry anomaly investigation for tag %s over %s minutes", tagID, win),
				Messages: []mcp.PromptMessage{
					{
						Role: "user",
						Content: mcp.ContentItem{
							Type: "text",
							Text: fmt.Sprintf("Investigate anomalous telemetry behavior for tag `%s` over the past %s minutes:\n"+
								"1. Call `list_tags` (search='%s', includeLive=true) to check unit, scale, offset, engMin/engMax bounds, and live reading.\n"+
								"2. Call `query_tag_history` (tagIds=['%s'], minutes=%s) to inspect trend, min/max/avg/stdDev, and sudden spikes or flatlines.\n"+
								"3. Call `list_alarms` (tagId='%s', scope='both') to check triggered alarm events.\n"+
								"4. Call `get_device_shadow` (tagId='%s') to check whether an unconverged setpoint write exists.\n"+
								"Provide a clear assessment of whether this is sensor/communication fault vs. real process drift.",
								tagID, win, tagID, tagID, win, tagID, tagID),
						},
					},
				},
			}, nil
		},
	})
}

// --- Shared Internal Data Builders (reused by both Tools & Resources, strictly redacted) ---

func (s *Server) buildGatewayOverview() map[string]any {
	cfg := s.cfg()
	acq := acquisition.RuntimeMetrics{}
	if s.engine != nil {
		acq = s.engine.Metrics()
	}
	avgLatencyMs := 0.0
	if acq.LatencySamples > 0 {
		avgLatencyMs = round1(float64(acq.LatencyTotalMs) / float64(acq.LatencySamples))
	}
	s.alarms.mu.RLock()
	activeAlarms := len(s.alarms.active)
	ruleCount := len(s.alarms.rules)
	s.alarms.mu.RUnlock()

	pendingShadow := 0
	if s.shadowStore != nil {
		pendingShadow = s.shadowStore.PendingCount()
	}

	storageInfo := map[string]any{"state": "disabled", "queued": 0, "written": 0, "dropped": 0, "sinksTotal": 0, "sinksOnline": 0}
	if s.storageMgr != nil {
		agg := s.storageMgr.AggregateStatus()
		statuses := s.storageMgr.ListStatuses()
		onlineSinks := 0
		for _, st := range statuses {
			if st.State == "online" {
				onlineSinks++
			}
		}
		storageInfo = map[string]any{
			"engine":      agg.Engine,
			"state":       agg.State,
			"queued":      agg.Queued,
			"written":     agg.Written,
			"dropped":     agg.Dropped,
			"error":       agg.Error,
			"sinksTotal":  len(statuses),
			"sinksOnline": onlineSinks,
		}
	}

	mcpCfg := s.mcpConfig()
	return map[string]any{
		"name":      "FactoryBridge Go Gateway",
		"version":   version.Version,
		"uptimeSec": int(time.Since(s.startedAt).Seconds()),
		"channels": map[string]any{
			"total":      len(cfg.Channels),
			"online":     acq.Online,
			"offline":    acq.Offline,
			"connecting": acq.Connecting,
			"disabled":   acq.Disabled,
			"error":      acq.Error,
		},
		"tagsTotal": len(cfg.Tags),
		"alarms": map[string]any{
			"active": activeAlarms,
			"rules":  ruleCount,
		},
		"shadowPending": pendingShadow,
		"acquisition": map[string]any{
			"samplesTotal":       acq.SamplesTotal,
			"lastLatencyMs":      acq.LastLatencyMs,
			"avgLatencyMs":       avgLatencyMs,
			"offlineTransitions": acq.OfflineTransitions,
			"recoveries":         acq.Recoveries,
		},
		"storage": storageInfo,
		"mcp": map[string]any{
			"protocolVersion": mcp.ProtocolVersion,
			"allowWriteTools": mcpCfg.AllowWriteTools,
		},
	}
}

func (s *Server) buildRedactedChannelSummaries(protocolFilter, stateFilter, searchFilter string) []map[string]any {
	cfg := s.cfg()
	statusMap := map[string]acquisition.ChannelStatus{}
	statsMap := map[string]acquisition.ChannelStats{}
	if s.engine != nil {
		for _, st := range s.engine.Statuses() {
			statusMap[st.ID] = st
		}
		statsMap = s.engine.ChannelStats()
	}
	tagCounts := make(map[string]int, len(cfg.Channels))
	for _, t := range cfg.Tags {
		tagCounts[t.ChannelID]++
	}

	protoF := strings.ToLower(strings.TrimSpace(protocolFilter))
	stateF := strings.ToLower(strings.TrimSpace(stateFilter))
	searchF := strings.ToLower(strings.TrimSpace(searchFilter))

	out := make([]map[string]any, 0, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		st, hasStatus := statusMap[ch.ID]
		liveState := "disabled"
		if hasStatus && st.State != "" {
			liveState = st.State
		} else if ch.Enabled {
			liveState = "unknown"
		}
		if protoF != "" && !strings.Contains(strings.ToLower(ch.Protocol), protoF) {
			continue
		}
		if stateF != "" && !strings.EqualFold(liveState, stateF) {
			continue
		}
		if searchF != "" {
			hay := strings.ToLower(ch.ID + " " + ch.Name + " " + ch.Host + " " + ch.Protocol)
			if !strings.Contains(hay, searchF) {
				continue
			}
		}

		safeCh := redactChannel(ch)
		stat := statsMap[ch.ID]
		row := map[string]any{
			"id":             safeCh.ID,
			"name":           safeCh.Name,
			"protocol":       safeCh.Protocol,
			"host":           safeCh.Host,
			"port":           safeCh.Port,
			"enabled":        safeCh.Enabled,
			"pollIntervalMs": safeCh.PollIntervalMs,
			"params":         safeCh.Params,
			"state":          liveState,
			"tagCount":       tagCounts[ch.ID],
			"samples":        stat.Samples,
			"errors":         stat.Errors,
			"avgCycleMs":     round1(stat.AvgCycleMs),
		}
		if hasStatus && st.Detail != "" {
			row["detail"] = st.Detail
		}
		if stat.LastSampleAt > 0 {
			row["lastSampleAt"] = stat.LastSampleAt
		}
		out = append(out, row)
	}
	return out
}

func (s *Server) buildRedactedDatabasesSummary() map[string]any {
	if s.storageMgr == nil {
		return map[string]any{"sinks": []any{}, "summary": map[string]any{"total": 0, "online": 0}}
	}
	configs := s.storageMgr.ListConfigs()
	statuses := s.storageMgr.ListStatuses()
	statusByID := make(map[string]storage.SinkStatus, len(statuses))
	for _, st := range statuses {
		statusByID[st.ID] = st
	}
	items := make([]map[string]any, 0, len(configs))
	online, enabled := 0, 0
	primaryReaderID := ""
	for _, cfg := range configs {
		st := statusByID[cfg.ID]
		redactedParams, _ := redactSecrets(cfg.Params).(map[string]any)
		if redactedParams == nil {
			redactedParams = map[string]any{}
		}
		if cfg.Enabled {
			enabled++
		}
		if st.State == "online" {
			online++
		}
		if cfg.Enabled && cfg.Routing.IsPrimaryReader {
			primaryReaderID = cfg.ID
		}
		items = append(items, map[string]any{
			"id":       cfg.ID,
			"name":     cfg.Name,
			"driver":   cfg.Driver,
			"enabled":  cfg.Enabled,
			"readOnly": cfg.ReadOnly,
			"params":   redactedParams,
			"routing":  cfg.Routing,
			"status":   st,
		})
	}
	return map[string]any{
		"sinks": items,
		"summary": map[string]any{
			"total":           len(items),
			"enabled":         enabled,
			"online":          online,
			"primaryReaderId": primaryReaderID,
		},
	}
}

func (s *Server) buildTemplateSummaries(protocolFilter, categoryFilter string, includeTags bool) []map[string]any {
	all := s.allTemplatesSnapshot()
	pFilter := strings.ToLower(strings.TrimSpace(protocolFilter))
	cFilter := strings.ToLower(strings.TrimSpace(categoryFilter))
	items := make([]map[string]any, 0, len(all))
	for _, tpl := range all {
		if pFilter != "" && !strings.Contains(strings.ToLower(tpl.Protocol), pFilter) {
			continue
		}
		if cFilter != "" && !strings.Contains(strings.ToLower(tpl.Category), cFilter) {
			continue
		}
		row := map[string]any{
			"id":             tpl.ID,
			"name":           tpl.Name,
			"protocol":       tpl.Protocol,
			"vendor":         tpl.Vendor,
			"model":          tpl.Model,
			"category":       tpl.Category,
			"description":    tpl.Description,
			"builtIn":        tpl.BuiltIn,
			"defaultPort":    tpl.DefaultPort,
			"pollIntervalMs": tpl.PollIntervalMs,
			"tagCount":       len(tpl.Tags),
			"variables":      extractTemplateVars(tpl.Tags),
		}
		if includeTags {
			row["tags"] = tpl.Tags
		}
		items = append(items, row)
	}
	sort.SliceStable(items, func(i, j int) bool {
		bi, _ := items[i]["builtIn"].(bool)
		bj, _ := items[j]["builtIn"].(bool)
		if bi != bj {
			return bi
		}
		return stringValue(items[i]["name"]) < stringValue(items[j]["name"])
	})
	return items
}

func (s *Server) snapshotMap() map[string]acquisition.Sample {
	if s.engine == nil {
		return map[string]acquisition.Sample{}
	}
	list := s.engine.Snapshot()
	out := make(map[string]acquisition.Sample, len(list))
	for _, sample := range list {
		out[sample.TagID] = sample
	}
	return out
}

func jsonResource(uri string, payload any) (mcp.ResourceContent, error) {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return mcp.ResourceContent{}, err
	}
	return mcp.ResourceContent{
		URI:      uri,
		MimeType: "application/json",
		Text:     string(b),
	}, nil
}

func clampInt(val, defVal, minVal, maxVal int) int {
	if val <= 0 {
		val = defVal
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func decodePrintableHex(hexStr string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(hexStr), " ", "")
	if clean == "" {
		return ""
	}
	raw, err := hex.DecodeString(clean)
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) {
		return ""
	}
	printable := 0
	total := 0
	for _, r := range string(raw) {
		total++
		if unicode.IsPrint(r) || r == '\n' || r == '\r' || r == '\t' {
			printable++
		}
	}
	if total == 0 || float64(printable)/float64(total) < 0.85 {
		return ""
	}
	text := string(raw)
	if len(text) > 512 {
		text = text[:512] + "…"
	}
	return text
}
