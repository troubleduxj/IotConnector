package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
)

const (
	sessionTTL  = 2 * time.Hour
	maxSessions = 4096
)

type sessionEntry struct {
	createdAt time.Time
	lastSeen  time.Time
	actor     string
}

// Server dispatches MCP JSON-RPC 2.0 requests and manages Streamable HTTP sessions.
type Server struct {
	info         ServerInfo
	instructions string

	mu                sync.RWMutex
	toolOrder         []string
	tools             map[string]ToolDef
	resourceOrder     []string
	resources         map[string]ResourceDef
	resourceTemplates []ResourceTemplateDef
	promptOrder       []string
	prompts           map[string]PromptDef

	sessionsMu sync.Mutex
	sessions   map[string]sessionEntry
}

// NewServer creates an empty MCP server ready for primitive registration.
func NewServer(info ServerInfo, instructions string) *Server {
	return &Server{
		info:         info,
		instructions: instructions,
		tools:        make(map[string]ToolDef),
		resources:    make(map[string]ResourceDef),
		prompts:      make(map[string]PromptDef),
		sessions:     make(map[string]sessionEntry),
	}
}

// RegisterTool adds or replaces a tool definition in deterministic registration order.
func (s *Server) RegisterTool(def ToolDef) {
	if def.Spec.InputSchema == nil {
		def.Spec.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if def.MinRole == "" {
		def.MinRole = auth.RoleViewer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[def.Spec.Name]; !exists {
		s.toolOrder = append(s.toolOrder, def.Spec.Name)
	}
	s.tools[def.Spec.Name] = def
}

// RegisterResource adds or replaces a static resource definition.
func (s *Server) RegisterResource(def ResourceDef) {
	if def.MinRole == "" {
		def.MinRole = auth.RoleViewer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.resources[def.Spec.URI]; !exists {
		s.resourceOrder = append(s.resourceOrder, def.Spec.URI)
	}
	s.resources[def.Spec.URI] = def
}

// RegisterResourceTemplate adds a parameterized resource template.
func (s *Server) RegisterResourceTemplate(def ResourceTemplateDef) {
	if def.MinRole == "" {
		def.MinRole = auth.RoleViewer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resourceTemplates = append(s.resourceTemplates, def)
}

// RegisterPrompt adds or replaces a prompt definition.
func (s *Server) RegisterPrompt(def PromptDef) {
	if def.MinRole == "" {
		def.MinRole = auth.RoleViewer
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.prompts[def.Spec.Name]; !exists {
		s.promptOrder = append(s.promptOrder, def.Spec.Name)
	}
	s.prompts[def.Spec.Name] = def
}

// ToolCounts returns the number of registered read-only and write tools.
func (s *Server) ToolCounts() (readOnly int, write int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, name := range s.toolOrder {
		if s.tools[name].IsWrite {
			write++
		} else {
			readOnly++
		}
	}
	return readOnly, write
}

// ToolSummary describes a registered tool for UI inspection.
type ToolSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	MinRole     string `json:"minRole"`
	IsWrite     bool   `json:"isWrite"`
}

// ListToolSummaries returns metadata for all registered tools in registration order.
func (s *Server) ListToolSummaries() []ToolSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ToolSummary, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		def := s.tools[name]
		out = append(out, ToolSummary{
			Name:        def.Spec.Name,
			Description: def.Spec.Description,
			MinRole:     string(def.MinRole),
			IsWrite:     def.IsWrite,
		})
	}
	return out
}

func (s *Server) createSession(actor string) string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	id := "mcp_" + hex.EncodeToString(buf[:])
	now := time.Now()
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if len(s.sessions) >= maxSessions {
		for k, v := range s.sessions {
			if now.Sub(v.lastSeen) > sessionTTL {
				delete(s.sessions, k)
			}
		}
		// If still full, evict oldest entry.
		if len(s.sessions) >= maxSessions {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range s.sessions {
				if oldestKey == "" || v.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.lastSeen
				}
			}
			if oldestKey != "" {
				delete(s.sessions, oldestKey)
			}
		}
	}
	s.sessions[id] = sessionEntry{createdAt: now, lastSeen: now, actor: actor}
	return id
}

func (s *Server) touchSession(id string) {
	if id == "" {
		return
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if entry, ok := s.sessions[id]; ok {
		entry.lastSeen = time.Now()
		s.sessions[id] = entry
	}
}

// DeleteSession terminates an active Streamable HTTP session.
func (s *Server) DeleteSession(id string) bool {
	if id == "" {
		return false
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	if _, ok := s.sessions[id]; ok {
		delete(s.sessions, id)
		return true
	}
	return false
}

// ServeHTTP handles MCP Streamable HTTP requests (POST / GET / DELETE /mcp).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request, caller Caller) {
	w.Header().Set(HeaderProtocolVersion, ProtocolVersion)
	switch r.Method {
	case http.MethodDelete:
		sid := strings.TrimSpace(r.Header.Get(HeaderSessionID))
		if sid != "" {
			s.DeleteSession(sid)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		// Server-initiated unsolicited SSE notifications are not enabled in M1;
		// per MCP 2025-03-26 Streamable HTTP spec, returning 405 tells clients to use POST.
		w.Header().Set("Allow", "POST, DELETE")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"error": map[string]any{
				"code":    CodeInvalidRequest,
				"message": "SSE stream not supported on GET /mcp; send JSON-RPC requests via POST /mcp",
			},
		})
		return
	case http.MethodPost:
		// Handled below.
	default:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeRPCJSON(w, http.StatusBadRequest, Response{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   NewRPCError(CodeParseError, "failed to read request body: "+err.Error()),
		})
		return
	}

	reqSessionID := strings.TrimSpace(r.Header.Get(HeaderSessionID))
	if reqSessionID != "" {
		s.touchSession(reqSessionID)
	}

	respBytes, isNotification, newSessionID := s.HandlePayload(r.Context(), caller, body)
	if newSessionID != "" {
		w.Header().Set(HeaderSessionID, newSessionID)
	} else if reqSessionID != "" {
		w.Header().Set(HeaderSessionID, reqSessionID)
	}

	if isNotification || len(respBytes) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// If a Streamable HTTP client explicitly requests text/event-stream without accepting application/json,
	// emit a single SSE message event containing the JSON-RPC response.
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "application/json") && !strings.Contains(accept, "*/*") {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", respBytes)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
}

func writeRPCJSON(w http.ResponseWriter, status int, resp Response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

// HandlePayload processes a raw JSON-RPC 2.0 single request or batch array.
// It returns the JSON response bytes (nil if notification-only), a boolean indicating
// whether all messages were notifications, and a new session ID if initialize ran.
func (s *Server) HandlePayload(ctx context.Context, caller Caller, raw []byte) ([]byte, bool, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		b, _ := json.Marshal(Response{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   NewRPCError(CodeParseError, "empty JSON-RPC payload"),
		})
		return b, false, ""
	}

	// Support JSON-RPC 2.0 batch arrays cleanly.
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			b, _ := json.Marshal(Response{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   NewRPCError(CodeParseError, "invalid JSON-RPC batch: "+err.Error()),
			})
			return b, false, ""
		}
		if len(batch) == 0 {
			b, _ := json.Marshal(Response{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   NewRPCError(CodeInvalidRequest, "empty JSON-RPC batch"),
			})
			return b, false, ""
		}
		responses := make([]Response, 0, len(batch))
		var newSID string
		for _, item := range batch {
			resp, isNotif, sid := s.handleSingle(ctx, caller, item)
			if sid != "" {
				newSID = sid
			}
			if !isNotif && resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			return nil, true, newSID
		}
		b, _ := json.Marshal(responses)
		return b, false, newSID
	}

	resp, isNotif, newSID := s.handleSingle(ctx, caller, trimmed)
	if isNotif || resp == nil {
		return nil, true, newSID
	}
	b, _ := json.Marshal(resp)
	return b, false, newSID
}

func (s *Server) handleSingle(ctx context.Context, caller Caller, raw []byte) (*Response, bool, string) {
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return &Response{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   NewRPCError(CodeParseError, "invalid JSON: "+err.Error()),
		}, false, ""
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		id := req.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		return &Response{
			JSONRPC: "2.0",
			ID:      id,
			Error:   NewRPCError(CodeInvalidRequest, "jsonrpc must be '2.0' and method is required"),
		}, false, ""
	}

	// Notifications have no response body.
	if strings.HasPrefix(req.Method, "notifications/") && req.IsNotification() {
		return nil, true, ""
	}

	var (
		result any
		rpcErr *RPCError
		newSID string
	)

	switch req.Method {
	case "initialize":
		result, newSID, rpcErr = s.handleInitialize(caller, req.Params)
	case "notifications/initialized":
		return nil, true, ""
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = s.handleToolsList(caller)
	case "tools/call":
		result, rpcErr = s.handleToolsCall(ctx, caller, req.Params)
	case "resources/list":
		result = s.handleResourcesList(caller)
	case "resources/templates/list":
		result = s.handleResourceTemplatesList(caller)
	case "resources/read":
		result, rpcErr = s.handleResourcesRead(ctx, caller, req.Params)
	case "prompts/list":
		result = s.handlePromptsList(caller)
	case "prompts/get":
		result, rpcErr = s.handlePromptsGet(ctx, caller, req.Params)
	default:
		if req.IsNotification() {
			return nil, true, ""
		}
		rpcErr = NewRPCError(CodeMethodNotFound, "method not found: "+req.Method)
	}

	if req.IsNotification() {
		return nil, true, newSID
	}

	resp := &Response{
		JSONRPC: "2.0",
		ID:      req.ID,
	}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		resp.Result = result
	}
	return resp, false, newSID
}

func (s *Server) handleInitialize(caller Caller, rawParams json.RawMessage) (map[string]any, string, *RPCError) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(rawParams) > 0 {
		_ = json.Unmarshal(rawParams, &params)
	}
	negotiated := ProtocolVersion
	if supportedProtocolVersions[params.ProtocolVersion] {
		negotiated = params.ProtocolVersion
	}
	sid := s.createSession(caller.Username)
	res := map[string]any{
		"protocolVersion": negotiated,
		"capabilities": Capabilities{
			Tools:     &ToolsCapability{ListChanged: false},
			Resources: &ResourcesCapability{Subscribe: false, ListChanged: false},
			Prompts:   &PromptsCapability{ListChanged: false},
		},
		"serverInfo": s.info,
	}
	if s.instructions != "" {
		res["instructions"] = s.instructions
	}
	return res, sid, nil
}

func (s *Server) handleToolsList(caller Caller) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	tools := make([]ToolSpec, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		def := s.tools[name]
		if def.IsWrite && !caller.AllowWriteTools {
			continue
		}
		if !auth.RoleAtLeast(caller.Role, def.MinRole) {
			continue
		}
		tools = append(tools, def.Spec)
	}
	return map[string]any{"tools": tools}
}

func (s *Server) handleToolsCall(ctx context.Context, caller Caller, rawParams json.RawMessage) (any, *RPCError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return nil, NewRPCError(CodeInvalidParams, "params.name is required")
	}
	s.mu.RLock()
	def, ok := s.tools[params.Name]
	s.mu.RUnlock()
	if !ok {
		return nil, NewRPCError(CodeMethodNotFound, "unknown tool: "+params.Name)
	}
	if def.IsWrite && !caller.AllowWriteTools {
		return nil, NewRPCError(CodeForbidden, fmt.Sprintf("write tool %q is disabled (mcp.allowWriteTools=false)", params.Name))
	}
	if !auth.RoleAtLeast(caller.Role, def.MinRole) {
		return nil, NewRPCError(CodeForbidden, fmt.Sprintf("tool %q requires role %q (caller has %q)", params.Name, def.MinRole, caller.Role))
	}
	args := params.Arguments
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	res, err := def.Handler(ctx, caller, args)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return nil, rpcErr
		}
		return ErrorResult(err.Error()), nil
	}
	if res.Content == nil {
		res.Content = []ContentItem{}
	}
	return res, nil
}

func (s *Server) handleResourcesList(caller Caller) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]ResourceSpec, 0, len(s.resourceOrder))
	for _, uri := range s.resourceOrder {
		def := s.resources[uri]
		if !auth.RoleAtLeast(caller.Role, def.MinRole) {
			continue
		}
		items = append(items, def.Spec)
	}
	return map[string]any{"resources": items}
}

func (s *Server) handleResourceTemplatesList(caller Caller) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]ResourceTemplateSpec, 0, len(s.resourceTemplates))
	for _, tpl := range s.resourceTemplates {
		if !auth.RoleAtLeast(caller.Role, tpl.MinRole) {
			continue
		}
		items = append(items, tpl.Spec)
	}
	return map[string]any{"resourceTemplates": items}
}

func (s *Server) handleResourcesRead(ctx context.Context, caller Caller, rawParams json.RawMessage) (any, *RPCError) {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || strings.TrimSpace(params.URI) == "" {
		return nil, NewRPCError(CodeInvalidParams, "params.uri is required")
	}
	uri := strings.TrimSpace(params.URI)

	s.mu.RLock()
	staticDef, staticOK := s.resources[uri]
	templates := append([]ResourceTemplateDef(nil), s.resourceTemplates...)
	s.mu.RUnlock()

	if staticOK {
		if !auth.RoleAtLeast(caller.Role, staticDef.MinRole) {
			return nil, NewRPCError(CodeForbidden, fmt.Sprintf("resource %q requires role %q", uri, staticDef.MinRole))
		}
		content, err := staticDef.Handler(ctx, caller, uri)
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				return nil, rpcErr
			}
			return nil, NewRPCError(CodeInternalError, err.Error())
		}
		return map[string]any{"contents": []ResourceContent{content}}, nil
	}

	for _, tpl := range templates {
		if tpl.Match == nil {
			continue
		}
		if param, matched := tpl.Match(uri); matched {
			if !auth.RoleAtLeast(caller.Role, tpl.MinRole) {
				return nil, NewRPCError(CodeForbidden, fmt.Sprintf("resource %q requires role %q", uri, tpl.MinRole))
			}
			content, err := tpl.Handler(ctx, caller, uri, param)
			if err != nil {
				var rpcErr *RPCError
				if errors.As(err, &rpcErr) {
					return nil, rpcErr
				}
				return nil, NewRPCError(CodeInternalError, err.Error())
			}
			return map[string]any{"contents": []ResourceContent{content}}, nil
		}
	}

	return nil, NewRPCError(CodeNotFound, "resource not found: "+uri)
}

func (s *Server) handlePromptsList(caller Caller) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := make([]PromptSpec, 0, len(s.promptOrder))
	for _, name := range s.promptOrder {
		def := s.prompts[name]
		if !auth.RoleAtLeast(caller.Role, def.MinRole) {
			continue
		}
		items = append(items, def.Spec)
	}
	return map[string]any{"prompts": items}
}

func (s *Server) handlePromptsGet(ctx context.Context, caller Caller, rawParams json.RawMessage) (any, *RPCError) {
	var params struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		return nil, NewRPCError(CodeInvalidParams, "params.name is required")
	}
	s.mu.RLock()
	def, ok := s.prompts[params.Name]
	s.mu.RUnlock()
	if !ok {
		return nil, NewRPCError(CodeNotFound, "prompt not found: "+params.Name)
	}
	if !auth.RoleAtLeast(caller.Role, def.MinRole) {
		return nil, NewRPCError(CodeForbidden, fmt.Sprintf("prompt %q requires role %q", params.Name, def.MinRole))
	}
	for _, arg := range def.Spec.Arguments {
		if arg.Required && strings.TrimSpace(params.Arguments[arg.Name]) == "" {
			return nil, NewRPCError(CodeInvalidParams, fmt.Sprintf("missing required prompt argument %q", arg.Name))
		}
	}
	res, err := def.Handler(ctx, caller, params.Arguments)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return nil, rpcErr
		}
		return nil, NewRPCError(CodeInternalError, err.Error())
	}
	return res, nil
}
