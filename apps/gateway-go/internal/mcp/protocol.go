// Package mcp implements a pure-Go, zero-dependency Model Context Protocol (MCP)
// server core supporting JSON-RPC 2.0 and Streamable HTTP (2025-03-26).
package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
)

const (
	// ProtocolVersion is the primary MCP specification version advertised by this server.
	ProtocolVersion = "2025-03-26"

	// HeaderSessionID carries the Streamable HTTP session identifier.
	HeaderSessionID = "Mcp-Session-Id"
	// HeaderProtocolVersion carries the negotiated MCP protocol version.
	HeaderProtocolVersion = "MCP-Protocol-Version"

	// Standard JSON-RPC 2.0 error codes.
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603

	// Application-level JSON-RPC error codes.
	CodeUnauthorized = -32001
	CodeForbidden    = -32003
	CodeNotFound     = -32004
)

var supportedProtocolVersions = map[string]bool{
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
}

// Request represents an incoming JSON-RPC 2.0 request or notification.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification returns true when the JSON-RPC message omits an id (or uses null id on notifications/*).
func (r Request) IsNotification() bool {
	return len(r.ID) == 0
}

// Response represents an outgoing JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a structured JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("mcp rpc error %d: %s", e.Code, e.Message)
}

// NewRPCError constructs a protocol-level JSON-RPC error.
func NewRPCError(code int, message string, data ...any) *RPCError {
	err := &RPCError{Code: code, Message: message}
	if len(data) > 0 {
		err.Data = data[0]
	}
	return err
}

// ServerInfo describes the MCP server identity returned during initialize.
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Capabilities advertises supported MCP primitives.
type Capabilities struct {
	Tools     *ToolsCapability     `json:"tools,omitempty"`
	Resources *ResourcesCapability `json:"resources,omitempty"`
	Prompts   *PromptsCapability   `json:"prompts,omitempty"`
}

type ToolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

type ResourcesCapability struct {
	Subscribe   bool `json:"subscribe"`
	ListChanged bool `json:"listChanged"`
}

type PromptsCapability struct {
	ListChanged bool `json:"listChanged"`
}

// Caller carries authenticated principal and policy flags for one MCP invocation.
type Caller struct {
	Username        string
	Role            auth.Role
	AllowWriteTools bool
}

// ContentItem is a standard MCP text content block.
type ContentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolAnnotations provides optional behavioral hints to MCP clients / LLMs.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// BoolPtr returns a pointer to b for annotation hints.
func BoolPtr(b bool) *bool { return &b }

// ToolSpec is the wire representation returned by tools/list.
type ToolSpec struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// ToolCallResult is the wire representation returned by tools/call.
type ToolCallResult struct {
	Content []ContentItem `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// JSONResult encodes v as pretty-printed JSON inside an MCP text content block.
func JSONResult(v any) ToolCallResult {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ErrorResult("failed to serialize tool result: " + err.Error())
	}
	return ToolCallResult{
		Content: []ContentItem{{Type: "text", Text: string(encoded)}},
	}
}

// TextResult wraps plain text as a successful MCP tool result.
func TextResult(text string) ToolCallResult {
	return ToolCallResult{
		Content: []ContentItem{{Type: "text", Text: text}},
	}
}

// ErrorResult wraps an execution error as a tool-level MCP error result (isError: true).
func ErrorResult(msg string) ToolCallResult {
	return ToolCallResult{
		Content: []ContentItem{{Type: "text", Text: msg}},
		IsError: true,
	}
}

// ToolHandler executes a registered MCP tool.
type ToolHandler func(ctx context.Context, caller Caller, args json.RawMessage) (ToolCallResult, error)

// ToolDef binds a ToolSpec with RBAC and write-safety metadata.
type ToolDef struct {
	Spec    ToolSpec
	MinRole auth.Role
	IsWrite bool
	Handler ToolHandler
}

// ResourceSpec is the wire representation returned by resources/list.
type ResourceSpec struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// ResourceTemplateSpec is the wire representation returned by resources/templates/list.
type ResourceTemplateSpec struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// ResourceContent represents one returned resource payload in resources/read.
type ResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

// ResourceHandler resolves a static resource URI.
type ResourceHandler func(ctx context.Context, caller Caller, uri string) (ResourceContent, error)

// ResourceDef registers a static resource.
type ResourceDef struct {
	Spec    ResourceSpec
	MinRole auth.Role
	Handler ResourceHandler
}

// ResourceTemplateDef registers a parameterized resource template.
type ResourceTemplateDef struct {
	Spec    ResourceTemplateSpec
	MinRole auth.Role
	Match   func(uri string) (param string, ok bool)
	Handler func(ctx context.Context, caller Caller, uri string, param string) (ResourceContent, error)
}

// PromptArgument describes a single argument to an MCP prompt template.
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// PromptSpec is the wire representation returned by prompts/list.
type PromptSpec struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

// PromptMessage represents a message in prompts/get output.
type PromptMessage struct {
	Role    string      `json:"role"`
	Content ContentItem `json:"content"`
}

// PromptResult is returned by prompts/get.
type PromptResult struct {
	Description string          `json:"description,omitempty"`
	Messages    []PromptMessage `json:"messages"`
}

// PromptDef registers a reusable MCP prompt.
type PromptDef struct {
	Spec    PromptSpec
	MinRole auth.Role
	Handler func(ctx context.Context, caller Caller, args map[string]string) (PromptResult, error)
}
