package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/audit"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/factorybridge/iotconnector/gateway-go/internal/version"
)

// 通道导入导出、诊断包、OpenAPI 文档。

const channelExportFormat = "factorybridge-channel@1"

// exportChannel 导出一个通道及其点位。敏感参数经 redactSecrets 处理，不以明文输出。
func (s *Server) exportChannel(w http.ResponseWriter, r *http.Request) {
	channelID := r.PathValue("channelID")
	current := s.cfg()

	var found *domain.Channel
	for i := range current.Channels {
		if current.Channels[i].ID == channelID {
			found = &current.Channels[i]
			break
		}
	}
	if found == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "channel not found"})
		return
	}

	raw, err := json.Marshal(found)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var channelMap map[string]any
	if err := json.Unmarshal(raw, &channelMap); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	redacted := redactSecrets(channelMap)

	tags := make([]domain.Tag, 0)
	for _, tag := range current.Tags {
		if tag.ChannelID == channelID {
			tags = append(tags, tag)
		}
	}

	filename := sanitizeFilename(found.Name) + ".channel.json"
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	writeJSON(w, http.StatusOK, map[string]any{
		"format":     channelExportFormat,
		"exportedAt": time.Now().UTC().Format(time.RFC3339),
		"channel":    redacted,
		"tags":       tags,
	})

	s.recordAudit(r, actor(r), "channel.export", channelID, map[string]any{"tags": len(tags)})
}

// sanitizeFilename 把 [A-Za-z0-9_-] 之外的每个字符替换为 "_"。
func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, ch := range name {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '_', ch == '-':
			b.WriteRune(ch)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

type channelImportBody struct {
	Channel domain.Channel `json:"channel"`
	Tags    []domain.Tag   `json:"tags"`
}

// importChannel 导入 exportChannel 产出的通道包。通道和点位总是分配新 ID。
func (s *Server) importChannel(w http.ResponseWriter, r *http.Request) {
	var body channelImportBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON"})
		return
	}

	channel := body.Channel
	if channel.Name == "" || channel.Protocol == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel.name & channel.protocol required"})
		return
	}
	if channel.Host == "" || channel.Port < 1 || channel.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "channel.host required and port must be 1..65535"})
		return
	}

	var details []string
	for i, tag := range body.Tags {
		if tag.Name == "" || tag.Address == "" {
			if len(details) < 20 {
				details = append(details, fmt.Sprintf("tags[%d]: name and address required", i))
			}
		}
	}
	if len(details) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "点位地址校验失败", "details": details})
		return
	}

	if channel.Params == nil {
		channel.Params = map[string]any{}
	}
	preserveSecrets(channel.Params)
	if status, msg := validateRDBChannelWritePolicy(r, channel.Protocol, nil, channel.Params); status != 0 {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	if status, msg := validateHTTPChannelWritePolicy(r, channel.Protocol, nil, channel.Params); status != 0 {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	if channel.PollIntervalMs == 0 {
		channel.PollIntervalMs = 1000
	} else if channel.PollIntervalMs < 50 {
		channel.PollIntervalMs = 50
	}
	channel.ID = newID("ch_")

	newTags := make([]domain.Tag, 0, len(body.Tags))
	for _, tag := range body.Tags {
		tag.ID = newID("tag_")
		tag.ChannelID = channel.ID
		newTags = append(newTags, tag)
	}

	s.configMu.Lock()
	for _, existing := range s.cfg().Channels {
		if existing.Name == channel.Name {
			s.configMu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "通道名已存在: " + channel.Name})
			return
		}
	}
	err := s.persistConfigLocked(func(c *config.Config) {
		c.Channels = append(c.Channels, channel)
		c.Tags = append(c.Tags, newTags...)
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{"channel": channel, "importedTags": len(newTags)})
	s.recordAudit(r, actor(r), "channel.import", channel.ID, map[string]any{"tags": len(newTags)})
}

// systemDiag 生成诊断 JSON。不含配置中的凭据和用户口令哈希。
func (s *Server) systemDiag(w http.ResponseWriter, r *http.Request) {
	current := s.cfg()

	alarmCount := 0
	if s.alarms != nil {
		alarmCount = len(s.alarms.rulesSnapshot())
	}

	var channelStatuses any = []any{}
	if s.engine != nil {
		channelStatuses = s.engine.Statuses()
	}

	auditEvents := []audit.Event{}
	if s.audit != nil {
		if events, err := s.audit.Recent(500); err == nil && events != nil {
			auditEvents = events
		}
	}

	w.Header().Set("Content-Disposition", `attachment; filename="factorybridge-diag.json"`)
	writeJSON(w, http.StatusOK, map[string]any{
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"info": map[string]any{
			"build":     version.Info(),
			"uptimeSec": int(time.Since(s.startedAt).Seconds()),
			"counts": map[string]any{
				"channels": len(current.Channels),
				"tags":     len(current.Tags),
				"alarms":   alarmCount,
			},
		},
		"channels": channelStatuses,
		"audit":    auditEvents,
	})
}

// openAPIDoc 从实例路由策略生成 OpenAPI 3.0.3 文档，自动提取路径参数、模块分组并附全量核心业务模型 Schema。
func (s *Server) openAPIDoc(w http.ResponseWriter, r *http.Request) {
	policies := s.RoutePolicies()
	patterns := make([]string, 0, len(policies))
	for pattern := range policies {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)

	paths := map[string]map[string]any{}
	for _, pattern := range patterns {
		parts := strings.SplitN(pattern, " ", 2)
		if len(parts) != 2 {
			continue
		}
		method, path := strings.ToLower(parts[0]), parts[1]
		policy := policies[pattern]

		security := []map[string]any{{"bearerAuth": []string{}}}
		role := string(policy.role)
		if policy.public {
			security = []map[string]any{}
			role = "public"
		} else if policy.allowPending {
			role = "signedIn"
		}

		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		op := map[string]any{
			"summary":    pattern,
			"tags":       []string{openAPITagForPath(path)},
			"security":   security,
			"x-min-role": role,
			"responses": map[string]any{
				"200":     map[string]any{"description": "成功"},
				"default": map[string]any{"description": "错误", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
			},
		}
		if pathParams := openAPIPathParameters(path); len(pathParams) > 0 {
			op["parameters"] = pathParams
		}
		if schemaRef := openAPIRequestSchema(method, path); schemaRef != "" {
			op["requestBody"] = map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{"schema": map[string]any{"$ref": schemaRef}},
				},
			}
		}
		if respRef := openAPIResponseSchema(method, path); respRef != nil {
			op["responses"].(map[string]any)["200"] = map[string]any{
				"description": "成功",
				"content": map[string]any{
					"application/json": map[string]any{"schema": respRef},
				},
			}
		}
		paths[path][method] = op
	}

	w.Header().Set("Content-Disposition", `attachment; filename="openapi.json"`)
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{
			"title":       "FactoryBridge Edge Gateway REST API",
			"version":     version.Version,
			"description": "所有路径也可加版本前缀访问：/api/v1/... 与 /api/... 等价，响应头 API-Version: 1。错误响应统一为 {ok:false, error, code}。",
		},
		"paths": paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{"type": "http", "scheme": "bearer"},
			},
			"schemas": openAPISchemas(),
		},
	})
}

func openAPIPathParameters(path string) []map[string]any {
	var params []map[string]any
	rest := path
	for {
		start := strings.IndexByte(rest, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(rest[start:], '}')
		if end < 0 {
			break
		}
		name := strings.TrimSpace(rest[start+1 : start+end])
		if name != "" {
			params = append(params, map[string]any{
				"name":     name,
				"in":       "path",
				"required": true,
				"schema":   map[string]any{"type": "string"},
			})
		}
		rest = rest[start+end+1:]
	}
	return params
}

func openAPITagForPath(path string) string {
	switch {
	case path == "/mcp", strings.HasPrefix(path, "/api/mcp"):
		return "MCP & AI"
	case strings.Contains(path, "/opcua/"), path == "/api/system/opcua-cert":
		return "OPC UA"
	case strings.Contains(path, "/rdb/"):
		return "SQL / RDB"
	case strings.Contains(path, "/http/"), strings.HasPrefix(path, "/api/ingest/http/"):
		return "HTTP / REST"
	case strings.HasPrefix(path, "/api/templates"), strings.HasSuffix(path, "/save-template"):
		return "Templates"
	case strings.HasPrefix(path, "/api/databases"):
		return "Databases (TSDB)"
	case strings.HasPrefix(path, "/api/channels"):
		return "Channels"
	case strings.HasPrefix(path, "/api/tags"):
		return "Tags"
	case strings.HasPrefix(path, "/api/alarms"), strings.HasPrefix(path, "/api/notifications"):
		return "Alarms & Notifications"
	case strings.HasPrefix(path, "/api/recipes"):
		return "Recipes"
	case strings.HasPrefix(path, "/api/scripts"):
		return "Scripts"
	case strings.HasPrefix(path, "/api/storage-tasks"), path == "/api/history":
		return "Storage & Historian"
	case strings.HasPrefix(path, "/api/northbound"), path == "/api/shadow":
		return "Northbound & Shadow"
	case strings.HasPrefix(path, "/api/auth"), strings.HasPrefix(path, "/api/users"):
		return "Auth & Users"
	default:
		return "System & Diagnostics"
	}
}

func openAPIRequestSchema(method, path string) string {
	switch method + " " + path {
	case "post /api/channels", "put /api/channels/{channelID}":
		return "#/components/schemas/Channel"
	case "post /api/tags", "put /api/tags/{tagID}":
		return "#/components/schemas/Tag"
	case "post /api/tags/batch":
		return "#/components/schemas/BatchTagsCreateRequest"
	case "put /api/tags/batch":
		return "#/components/schemas/BatchTagsUpdateRequest"
	case "post /api/tags/batch-delete":
		return "#/components/schemas/BatchTagsDeleteRequest"
	case "post /api/templates", "put /api/templates/{templateID}":
		return "#/components/schemas/DeviceTemplate"
	case "post /api/channels/{channelID}/save-template":
		return "#/components/schemas/TemplateFromChannelRequest"
	case "post /api/templates/{templateID}/apply":
		return "#/components/schemas/ApplyTemplateRequest"
	case "post /api/databases", "put /api/databases/{sinkID}", "post /api/databases/test":
		return "#/components/schemas/DatabaseSink"
	case "post /api/databases/{sinkID}/query":
		return "#/components/schemas/DatabaseQueryRequest"
	case "post /api/channels/{channelID}/rdb/introspect":
		return "#/components/schemas/RDBIntrospectRequest"
	case "post /api/channels/{channelID}/rdb/cursor/reset", "post /api/channels/{channelID}/http/cursor/reset":
		return "#/components/schemas/CursorResetRequest"
	case "post /api/channels/{channelID}/http/probe":
		return "#/components/schemas/HTTPProbeRequest"
	case "post /api/channels/{channelID}/opcua/endpoints":
		return "#/components/schemas/OPCUAEndpointsRequest"
	case "post /api/channels/{channelID}/opcua/browse":
		return "#/components/schemas/OPCUABrowseRequest"
	case "post /api/alarms", "put /api/alarms/{alarmID}":
		return "#/components/schemas/AlarmRule"
	case "post /api/recipes", "put /api/recipes/{recipeID}":
		return "#/components/schemas/Recipe"
	case "post /api/scripts", "put /api/scripts/{scriptID}":
		return "#/components/schemas/ScriptConfig"
	case "post /api/storage-tasks", "put /api/storage-tasks/{taskID}":
		return "#/components/schemas/StorageTask"
	case "put /api/mcp/config":
		return "#/components/schemas/MCPConfig"
	case "post /api/mcp/keys":
		return "#/components/schemas/CreateAgentAPIKeyRequest"
	}
	return ""
}

func openAPIResponseSchema(method, path string) any {
	switch method + " " + path {
	case "get /api/health":
		return map[string]any{"$ref": "#/components/schemas/HealthResponse"}
	case "get /api/channels":
		return map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Channel"}}
	case "get /api/tags":
		return map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Tag"}}
	case "post /api/tags/batch":
		return map[string]any{"$ref": "#/components/schemas/BatchTagsCreateResponse"}
	case "put /api/tags/batch":
		return map[string]any{"$ref": "#/components/schemas/BatchTagsUpdateResponse"}
	case "post /api/tags/batch-delete":
		return map[string]any{"$ref": "#/components/schemas/BatchTagsDeleteResponse"}
	case "get /api/templates":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":        map[string]any{"type": "boolean"},
			"templates": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/DeviceTemplate"}},
		}}
	case "post /api/templates/{templateID}/apply":
		return map[string]any{"$ref": "#/components/schemas/ApplyTemplateResponse"}
	case "get /api/databases":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":    map[string]any{"type": "boolean"},
			"sinks": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/DatabaseSink"}},
		}}
	case "post /api/databases/{sinkID}/query":
		return map[string]any{"$ref": "#/components/schemas/DatabaseQueryResponse"}
	case "get /api/databases/{sinkID}/outbox":
		return map[string]any{"$ref": "#/components/schemas/DatabaseOutboxStatus"}
	case "post /api/channels/{channelID}/rdb/introspect":
		return map[string]any{"$ref": "#/components/schemas/RDBIntrospectResponse"}
	case "get /api/channels/{channelID}/rdb/cursor", "get /api/channels/{channelID}/http/cursor":
		return map[string]any{"$ref": "#/components/schemas/CursorResponse"}
	case "post /api/channels/{channelID}/http/probe":
		return map[string]any{"$ref": "#/components/schemas/HTTPProbeResponse"}
	case "post /api/channels/{channelID}/opcua/endpoints":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":        map[string]any{"type": "boolean"},
			"endpoints": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/OPCUAEndpointInfo"}},
		}}
	case "post /api/channels/{channelID}/opcua/browse":
		return map[string]any{"$ref": "#/components/schemas/OPCUABrowseResult"}
	case "get /api/config/versions":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":       map[string]any{"type": "boolean"},
			"versions": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/ConfigVersion"}},
		}}
	case "get /api/mcp/config":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":              map[string]any{"type": "boolean"},
			"config":          map[string]any{"$ref": "#/components/schemas/MCPConfig"},
			"endpointPath":    map[string]any{"type": "string"},
			"protocolVersion": map[string]any{"type": "string"},
		}}
	case "get /api/mcp/keys":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":   map[string]any{"type": "boolean"},
			"keys": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/AgentAPIKey"}},
		}}
	case "post /api/mcp/keys":
		return map[string]any{"type": "object", "properties": map[string]any{
			"ok":           map[string]any{"type": "boolean"},
			"key":          map[string]any{"$ref": "#/components/schemas/AgentAPIKey"},
			"plaintextKey": map[string]any{"type": "string"},
		}}
	}
	return nil
}

func openAPISchemas() map[string]any {
	return map[string]any{
		"Error": map[string]any{
			"type":     "object",
			"required": []string{"ok", "error", "code"},
			"properties": map[string]any{
				"ok":    map[string]any{"type": "boolean", "enum": []bool{false}},
				"error": map[string]any{"type": "string", "description": "可读消息"},
				"code":  map[string]any{"type": "string", "description": "机器可读代码，如 bad_request、unauthorized、forbidden、not_found、conflict、internal"},
			},
			"additionalProperties": true,
		},
		"HealthResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":        map[string]any{"type": "boolean"},
				"uptimeSec": map[string]any{"type": "integer"},
				"channels":  map[string]any{"type": "integer"},
				"tags":      map[string]any{"type": "integer"},
			},
		},
		"Channel": map[string]any{
			"type":     "object",
			"required": []string{"name", "protocol", "host", "port"},
			"properties": map[string]any{
				"id":             map[string]any{"type": "string"},
				"name":           map[string]any{"type": "string"},
				"protocol":       map[string]any{"type": "string"},
				"host":           map[string]any{"type": "string"},
				"port":           map[string]any{"type": "integer"},
				"enabled":        map[string]any{"type": "boolean"},
				"pollIntervalMs": map[string]any{"type": "integer"},
				"params":         map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"Tag": map[string]any{
			"type":     "object",
			"required": []string{"channelId", "name", "address"},
			"properties": map[string]any{
				"id":          map[string]any{"type": "string"},
				"channelId":   map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"address":     map[string]any{"type": "string"},
				"dataType":    map[string]any{"type": "string"},
				"unit":        map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"scale":       map[string]any{"type": "number"},
				"offset":      map[string]any{"type": "number"},
				"engMin":      map[string]any{"type": "number"},
				"engMax":      map[string]any{"type": "number"},
			},
		},
		"BatchTagsCreateRequest": map[string]any{
			"type":     "object",
			"required": []string{"tags"},
			"properties": map[string]any{
				"channelId":      map[string]any{"type": "string"},
				"skipDuplicates": map[string]any{"type": "boolean"},
				"tags":           map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Tag"}},
			},
		},
		"BatchTagsCreateResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":               map[string]any{"type": "boolean"},
				"createdCount":     map[string]any{"type": "integer"},
				"skipped":          map[string]any{"type": "integer"},
				"skippedAddresses": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"created":          map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Tag"}},
			},
		},
		"BatchTagsUpdateRequest": map[string]any{
			"type":     "object",
			"required": []string{"tagIds", "patch"},
			"properties": map[string]any{
				"tagIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"patch":  map[string]any{"type": "object", "additionalProperties": true, "description": "允许字段：dataType、unit、scale、offset、engMin、engMax、description"},
			},
		},
		"BatchTagsUpdateResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":           map[string]any{"type": "boolean"},
				"updatedCount": map[string]any{"type": "integer"},
				"missingIds":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		"BatchTagsDeleteRequest": map[string]any{
			"type":     "object",
			"required": []string{"tagIds"},
			"properties": map[string]any{
				"tagIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		"BatchTagsDeleteResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":           map[string]any{"type": "boolean"},
				"deletedCount": map[string]any{"type": "integer"},
				"missingIds":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		"DeviceTemplateTag": map[string]any{
			"type":     "object",
			"required": []string{"key", "address"},
			"properties": map[string]any{
				"key":         map[string]any{"type": "string"},
				"address":     map[string]any{"type": "string"},
				"dataType":    map[string]any{"type": "string"},
				"unit":        map[string]any{"type": "string"},
				"scale":       map[string]any{"type": "number"},
				"offset":      map[string]any{"type": "number"},
				"engMin":      map[string]any{"type": "number"},
				"engMax":      map[string]any{"type": "number"},
				"description": map[string]any{"type": "string"},
			},
		},
		"DeviceTemplate": map[string]any{
			"type":     "object",
			"required": []string{"name", "protocol", "tags"},
			"properties": map[string]any{
				"id":             map[string]any{"type": "string"},
				"name":           map[string]any{"type": "string"},
				"vendor":         map[string]any{"type": "string"},
				"model":          map[string]any{"type": "string"},
				"category":       map[string]any{"type": "string"},
				"protocol":       map[string]any{"type": "string"},
				"defaultPort":    map[string]any{"type": "integer"},
				"pollIntervalMs": map[string]any{"type": "integer"},
				"defaultParams":  map[string]any{"type": "object", "additionalProperties": true},
				"tags":           map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/DeviceTemplateTag"}},
				"description":    map[string]any{"type": "string"},
				"builtIn":        map[string]any{"type": "boolean"},
				"updatedAt":      map[string]any{"type": "integer"},
			},
		},
		"TemplateFromChannelRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string"},
				"vendor":      map[string]any{"type": "string"},
				"model":       map[string]any{"type": "string"},
				"category":    map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
			},
		},
		"ApplyTemplateRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode":           map[string]any{"type": "string", "enum": []string{"create_channel", "append_tags"}},
				"channelId":      map[string]any{"type": "string"},
				"channelName":    map[string]any{"type": "string"},
				"host":           map[string]any{"type": "string"},
				"port":           map[string]any{"type": "integer"},
				"pollIntervalMs": map[string]any{"type": "integer"},
				"enabled":        map[string]any{"type": "boolean"},
				"params":         map[string]any{"type": "object", "additionalProperties": true},
				"tagPrefix":      map[string]any{"type": "string"},
				"vars":           map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"addressOffset":  map[string]any{"type": "integer"},
				"skipDuplicates": map[string]any{"type": "boolean"},
			},
		},
		"ApplyTemplateResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":               map[string]any{"type": "boolean"},
				"mode":             map[string]any{"type": "string"},
				"channel":          map[string]any{"$ref": "#/components/schemas/Channel"},
				"createdCount":     map[string]any{"type": "integer"},
				"skipped":          map[string]any{"type": "integer"},
				"skippedAddresses": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"tags":             map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Tag"}},
			},
		},
		"DatabaseSink": map[string]any{
			"type":     "object",
			"required": []string{"name", "engine"},
			"properties": map[string]any{
				"id":            map[string]any{"type": "string"},
				"name":          map[string]any{"type": "string"},
				"engine":        map[string]any{"type": "string", "enum": []string{"tdengine", "influxdb2", "iotdb", "sqlite"}},
				"enabled":       map[string]any{"type": "boolean"},
				"isPrimaryRead": map[string]any{"type": "boolean"},
				"retentionDays": map[string]any{"type": "integer"},
				"routing":       map[string]any{"type": "object", "additionalProperties": true},
				"config":        map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"DatabaseQueryRequest": map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string"},
				"limit": map[string]any{"type": "integer"},
			},
		},
		"DatabaseQueryResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":         map[string]any{"type": "boolean"},
				"columns":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"rows":       map[string]any{"type": "array", "items": map[string]any{"type": "array"}},
				"truncated":  map[string]any{"type": "boolean"},
				"durationMs": map[string]any{"type": "integer"},
			},
		},
		"DatabaseOutboxStatus": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":      map[string]any{"type": "boolean"},
				"pending": map[string]any{"type": "integer"},
				"max":     map[string]any{"type": "integer"},
			},
		},
		"RDBIntrospectRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"table":  map[string]any{"type": "string"},
				"host":   map[string]any{"type": "string"},
				"port":   map[string]any{"type": "integer"},
				"params": map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"RDBIntrospectResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":      map[string]any{"type": "boolean"},
				"engine":  map[string]any{"type": "string"},
				"tables":  map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"columns": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"preview": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			},
		},
		"HTTPProbeRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"endpoint": map[string]any{"type": "string"},
				"host":     map[string]any{"type": "string"},
				"port":     map[string]any{"type": "integer"},
				"params":   map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"HTTPProbeResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":     map[string]any{"type": "boolean"},
				"result": map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"CursorResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":        map[string]any{"type": "boolean"},
				"cursor":    map[string]any{"type": "string"},
				"hasCursor": map[string]any{"type": "boolean"},
			},
		},
		"CursorResetRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"cursor": map[string]any{"type": "string"},
			},
		},
		"OPCUAEndpointsRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"endpointUrl": map[string]any{"type": "string"},
				"host":        map[string]any{"type": "string"},
				"port":        map[string]any{"type": "integer"},
				"params":      map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"OPCUAEndpointInfo": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"endpointUrl":      map[string]any{"type": "string"},
				"securityMode":     map[string]any{"type": "string"},
				"securityPolicy":   map[string]any{"type": "string"},
				"securityLevel":    map[string]any{"type": "integer"},
				"userTokenTypes":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"serverName":       map[string]any{"type": "string"},
				"serverProductUri": map[string]any{"type": "string"},
			},
		},
		"OPCUABrowseRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"nodeId":        map[string]any{"type": "string"},
				"maxNodes":      map[string]any{"type": "integer"},
				"includeValues": map[string]any{"type": "boolean"},
				"filter":        map[string]any{"type": "string"},
				"host":          map[string]any{"type": "string"},
				"port":          map[string]any{"type": "integer"},
				"params":        map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"OPCUABrowseResult": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ok":            map[string]any{"type": "boolean"},
				"parentNodeId":  map[string]any{"type": "string"},
				"totalReturned": map[string]any{"type": "integer"},
				"truncated":     map[string]any{"type": "boolean"},
				"nodes":         map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			},
		},
		"AlarmRule": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":             map[string]any{"type": "string"},
				"name":           map[string]any{"type": "string"},
				"tagId":          map[string]any{"type": "string"},
				"kind":           map[string]any{"type": "string"},
				"threshold":      map[string]any{"type": "number"},
				"deadband":       map[string]any{"type": "number"},
				"minIntervalSec": map[string]any{"type": "integer"},
				"enabled":        map[string]any{"type": "boolean"},
			},
		},
		"Recipe": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":          map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"items":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			},
		},
		"ScriptConfig": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":          map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"code":        map[string]any{"type": "string"},
				"enabled":     map[string]any{"type": "boolean"},
				"trigger":     map[string]any{"type": "object"},
			},
		},
		"StorageTask": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":         map[string]any{"type": "string"},
				"name":       map[string]any{"type": "string"},
				"enabled":    map[string]any{"type": "boolean"},
				"trigger":    map[string]any{"type": "string"},
				"intervalMs": map[string]any{"type": "integer"},
				"condition":  map[string]any{"type": "string"},
				"tagIds":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		"ConfigVersion": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"version": map[string]any{"type": "integer"},
				"savedAt": map[string]any{"type": "integer"},
				"actor":   map[string]any{"type": "string"},
				"sha256":  map[string]any{"type": "string"},
			},
		},
		"MCPConfig": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"enabled":            map[string]any{"type": "boolean"},
				"allowWriteTools":    map[string]any{"type": "boolean"},
				"requireEngBounds":   map[string]any{"type": "boolean"},
				"rateLimitPerMin":    map[string]any{"type": "integer"},
				"writableChannelIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"writableTagIds":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		},
		"AgentAPIKey": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":         map[string]any{"type": "string"},
				"name":       map[string]any{"type": "string"},
				"prefix":     map[string]any{"type": "string"},
				"role":       map[string]any{"type": "string", "enum": []string{"viewer", "operator", "engineer"}},
				"createdAt":  map[string]any{"type": "integer"},
				"createdBy":  map[string]any{"type": "string"},
				"expiresAt":  map[string]any{"type": "integer"},
				"lastUsedAt": map[string]any{"type": "integer"},
			},
		},
		"CreateAgentAPIKeyRequest": map[string]any{
			"type":     "object",
			"required": []string{"name"},
			"properties": map[string]any{
				"name":          map[string]any{"type": "string"},
				"role":          map[string]any{"type": "string", "enum": []string{"viewer", "operator", "engineer"}},
				"expiresInDays": map[string]any{"type": "integer"},
			},
		},
	}
}
