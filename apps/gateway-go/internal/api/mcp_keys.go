package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
)

const (
	mcpAPIKeysKVKey     = "mcp_api_keys"
	mcpAPIKeyPrefix     = "fbk_"
	maxAgentAPIKeys     = 100
	maxAgentKeyNameLen  = 80
	keyTouchMinInterval = 60 * time.Second
)

// MCPConfig controls MCP server availability and write-operation guardrails.
// Persisted in config.Raw["mcp"] so it participates in config versioning & backup.
type MCPConfig struct {
	Enabled            bool     `json:"enabled"`
	AllowWriteTools    bool     `json:"allowWriteTools"`
	RequireEngBounds   bool     `json:"requireEngBounds"`
	RateLimitPerMin    int      `json:"rateLimitPerMin"`
	WritableChannelIDs []string `json:"writableChannelIds"`
	WritableTagIDs     []string `json:"writableTagIds"`
}

const defaultMCPRateLimitPerMin = 120

func defaultMCPConfig() MCPConfig {
	return MCPConfig{
		Enabled:            true,
		AllowWriteTools:    false,
		RequireEngBounds:   true,
		RateLimitPerMin:    defaultMCPRateLimitPerMin,
		WritableChannelIDs: []string{},
		WritableTagIDs:     []string{},
	}
}

func (s *Server) mcpConfig() MCPConfig {
	cfg := defaultMCPConfig()
	raw, ok := s.cfg().Raw["mcp"].(map[string]any)
	if !ok || raw == nil {
		return cfg
	}
	if v, ok := raw["enabled"].(bool); ok {
		cfg.Enabled = v
	}
	if v, ok := raw["allowWriteTools"].(bool); ok {
		cfg.AllowWriteTools = v
	}
	if v, ok := raw["requireEngBounds"].(bool); ok {
		cfg.RequireEngBounds = v
	}
	if v, ok := raw["rateLimitPerMin"].(float64); ok && v >= 1 {
		cfg.RateLimitPerMin = clampInt(int(v), defaultMCPRateLimitPerMin, 1, 6000)
	}
	cfg.WritableChannelIDs = uniqueNonEmptyStrings(extractStringList(raw["writableChannelIds"]))
	cfg.WritableTagIDs = uniqueNonEmptyStrings(extractStringList(raw["writableTagIds"]))
	return cfg
}

func extractStringList(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		if strArr, ok := raw.([]string); ok {
			return append([]string(nil), strArr...)
		}
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if str, ok := item.(string); ok {
			if trimmed := strings.TrimSpace(str); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func uniqueNonEmptyStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// AgentAPIKey is the public metadata for a dedicated external AI Agent API Key.
// The secret material is never stored or returned after initial creation.
type AgentAPIKey struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`
	Role       auth.Role `json:"role"`
	CreatedAt  int64     `json:"createdAt"`
	CreatedBy  string    `json:"createdBy"`
	ExpiresAt  int64     `json:"expiresAt,omitempty"`
	LastUsedAt int64     `json:"lastUsedAt,omitempty"`
}

type storedAgentAPIKey struct {
	AgentAPIKey
	KeyHash string `json:"keyHash"`
}

type mcpKeyStore struct {
	mu   sync.RWMutex
	db   *db.DB
	keys []storedAgentAPIKey
}

func newMCPKeyStore(stateDB *db.DB) *mcpKeyStore {
	store := &mcpKeyStore{
		db:   stateDB,
		keys: []storedAgentAPIKey{},
	}
	store.load(context.Background())
	return store
}

func (st *mcpKeyStore) load(ctx context.Context) {
	if st == nil || st.db == nil {
		return
	}
	var raw string
	err := st.db.RO().QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, mcpAPIKeysKVKey).Scan(&raw)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return
		}
		return
	}
	var loaded []storedAgentAPIKey
	if json.Unmarshal([]byte(raw), &loaded) == nil && loaded != nil {
		st.mu.Lock()
		st.keys = loaded
		st.mu.Unlock()
	}
}

func (st *mcpKeyStore) persistLocked(ctx context.Context) error {
	if st == nil || st.db == nil {
		return nil
	}
	encoded, err := json.Marshal(st.keys)
	if err != nil {
		return err
	}
	_, err = st.db.ExecContext(ctx,
		`INSERT INTO kv(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		mcpAPIKeysKVKey, string(encoded))
	return err
}

func hashAgentAPIKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

func generateAgentAPIKey() (plaintext string, prefix string, hash string, err error) {
	var raw [24]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", "", "", err
	}
	tokenPart := base64.RawURLEncoding.EncodeToString(raw[:])
	plaintext = mcpAPIKeyPrefix + tokenPart
	prefix = mcpAPIKeyPrefix + tokenPart[:6]
	hash = hashAgentAPIKey(plaintext)
	return plaintext, prefix, hash, nil
}

func isAllowedAgentRole(role auth.Role) bool {
	// Cap AI Agent API Keys at engineer so no Agent key can perform admin user/security mutations.
	return role == auth.RoleViewer || role == auth.RoleOperator || role == auth.RoleEngineer
}

// Create generates and persists a new Agent API Key, returning public metadata and the one-time plaintext secret.
func (st *mcpKeyStore) Create(ctx context.Context, name string, role auth.Role, createdBy string, expiresInDays int) (AgentAPIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxAgentKeyNameLen {
		return AgentAPIKey{}, "", fmt.Errorf("name is required (1..%d characters)", maxAgentKeyNameLen)
	}
	if !isAllowedAgentRole(role) {
		return AgentAPIKey{}, "", fmt.Errorf("agent key role must be viewer, operator, or engineer")
	}
	if expiresInDays < 0 || expiresInDays > 3650 {
		return AgentAPIKey{}, "", fmt.Errorf("expiresInDays must be between 0 and 3650")
	}

	plaintext, prefix, hash, err := generateAgentAPIKey()
	if err != nil {
		return AgentAPIKey{}, "", fmt.Errorf("generate key: %w", err)
	}

	now := time.Now()
	nowMs := now.UnixMilli()
	var expiresAt int64
	if expiresInDays > 0 {
		expiresAt = now.Add(time.Duration(expiresInDays) * 24 * time.Hour).UnixMilli()
	}

	rec := storedAgentAPIKey{
		AgentAPIKey: AgentAPIKey{
			ID:        newID("key_"),
			Name:      name,
			Prefix:    prefix,
			Role:      role,
			CreatedAt: nowMs,
			CreatedBy: createdBy,
			ExpiresAt: expiresAt,
		},
		KeyHash: hash,
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.keys) >= maxAgentAPIKeys {
		return AgentAPIKey{}, "", fmt.Errorf("maximum agent API key limit (%d) reached; delete unused keys first", maxAgentAPIKeys)
	}
	prev := append([]storedAgentAPIKey(nil), st.keys...)
	st.keys = append(st.keys, rec)
	if err := st.persistLocked(ctx); err != nil {
		st.keys = prev
		return AgentAPIKey{}, "", err
	}
	return rec.AgentAPIKey, plaintext, nil
}

// List returns all Agent API Keys ordered newest first, strictly without key hashes.
func (st *mcpKeyStore) List() []AgentAPIKey {
	if st == nil {
		return []AgentAPIKey{}
	}
	st.mu.RLock()
	out := make([]AgentAPIKey, 0, len(st.keys))
	for _, rec := range st.keys {
		out = append(out, rec.AgentAPIKey)
	}
	st.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

// Delete removes an Agent API Key by ID and returns true if it existed.
func (st *mcpKeyStore) Delete(ctx context.Context, id string) (AgentAPIKey, bool, error) {
	if st == nil {
		return AgentAPIKey{}, false, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for i, rec := range st.keys {
		if rec.ID == id {
			prev := append([]storedAgentAPIKey(nil), st.keys...)
			st.keys = append(st.keys[:i], st.keys[i+1:]...)
			if err := st.persistLocked(ctx); err != nil {
				st.keys = prev
				return AgentAPIKey{}, false, err
			}
			return rec.AgentAPIKey, true, nil
		}
	}
	return AgentAPIKey{}, false, nil
}

// Authenticate validates a bearer token with prefix fbk_ in constant time and updates lastUsedAt.
func (st *mcpKeyStore) Authenticate(ctx context.Context, token string) (auth.Principal, bool) {
	if st == nil || !strings.HasPrefix(token, mcpAPIKeyPrefix) {
		return auth.Principal{}, false
	}
	candidateHash := []byte(hashAgentAPIKey(token))
	nowMs := time.Now().UnixMilli()

	st.mu.RLock()
	matchedIdx := -1
	var matched storedAgentAPIKey
	for i, rec := range st.keys {
		if subtle.ConstantTimeCompare([]byte(rec.KeyHash), candidateHash) == 1 {
			matchedIdx = i
			matched = rec
		}
	}
	st.mu.RUnlock()

	if matchedIdx < 0 {
		return auth.Principal{}, false
	}
	if matched.ExpiresAt > 0 && nowMs >= matched.ExpiresAt {
		return auth.Principal{}, false
	}

	// Throttle lastUsedAt persistence to avoid write amplification on hot MCP polling.
	if nowMs-matched.LastUsedAt >= keyTouchMinInterval.Milliseconds() {
		st.mu.Lock()
		for i := range st.keys {
			if st.keys[i].ID == matched.ID && nowMs-st.keys[i].LastUsedAt >= keyTouchMinInterval.Milliseconds() {
				st.keys[i].LastUsedAt = nowMs
				_ = st.persistLocked(ctx)
				break
			}
		}
		st.mu.Unlock()
	}

	return auth.Principal{
		UserID:   matched.ID,
		Username: "agent:" + matched.Name,
		Role:     matched.Role,
	}, true
}

// --- HTTP Handlers for MCP Configuration & Agent API Key Management ---

func (s *Server) getMCPConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.mcpConfig()
	readOnly, writeCount := 0, 0
	var tools []mcp.ToolSummary
	if s.mcpServer != nil {
		readOnly, writeCount = s.mcpServer.ToolCounts()
		tools = s.mcpServer.ListToolSummaries()
	} else {
		tools = []mcp.ToolSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"config":          cfg,
		"endpointPath":    "/mcp",
		"protocolVersion": mcp.ProtocolVersion,
		"toolCounts": map[string]int{
			"readOnly": readOnly,
			"write":    writeCount,
			"total":    readOnly + writeCount,
		},
		"tools": tools,
	})
}

func (s *Server) updateMCPConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled            *bool    `json:"enabled"`
		AllowWriteTools    *bool    `json:"allowWriteTools"`
		RequireEngBounds   *bool    `json:"requireEngBounds"`
		RateLimitPerMin    *int     `json:"rateLimitPerMin"`
		WritableChannelIDs []string `json:"writableChannelIds"`
		WritableTagIDs     []string `json:"writableTagIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid MCP config JSON"})
		return
	}

	s.configMu.Lock()
	next := s.mcpConfig()
	if body.Enabled != nil {
		next.Enabled = *body.Enabled
	}
	if body.AllowWriteTools != nil {
		next.AllowWriteTools = *body.AllowWriteTools
	}
	if body.RequireEngBounds != nil {
		next.RequireEngBounds = *body.RequireEngBounds
	}
	if body.RateLimitPerMin != nil {
		next.RateLimitPerMin = clampInt(*body.RateLimitPerMin, defaultMCPRateLimitPerMin, 1, 6000)
	}
	if body.WritableChannelIDs != nil {
		next.WritableChannelIDs = uniqueNonEmptyStrings(body.WritableChannelIDs)
	}
	if body.WritableTagIDs != nil {
		next.WritableTagIDs = uniqueNonEmptyStrings(body.WritableTagIDs)
	}
	err := s.commitRawLocked("mcp", map[string]any{
		"enabled":            next.Enabled,
		"allowWriteTools":    next.AllowWriteTools,
		"requireEngBounds":   next.RequireEngBounds,
		"rateLimitPerMin":    next.RateLimitPerMin,
		"writableChannelIds": next.WritableChannelIDs,
		"writableTagIds":     next.WritableTagIDs,
	})
	s.configMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "mcp.config.update", "mcp", map[string]any{
		"enabled":            next.Enabled,
		"allowWriteTools":    next.AllowWriteTools,
		"requireEngBounds":   next.RequireEngBounds,
		"writableChannelIds": len(next.WritableChannelIDs),
		"writableTagIds":     len(next.WritableTagIDs),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": next})
}

func (s *Server) listMCPKeys(w http.ResponseWriter, r *http.Request) {
	keys := s.mcpKeys.List()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": keys})
}

func (s *Server) createMCPKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string    `json:"name"`
		Role          auth.Role `json:"role"`
		ExpiresInDays int       `json:"expiresInDays"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid API key JSON"})
		return
	}
	if body.Role == "" {
		body.Role = auth.RoleViewer
	}
	key, plaintext, err := s.mcpKeys.Create(r.Context(), body.Name, body.Role, actor(r), body.ExpiresInDays)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "mcp.key.create", key.ID, map[string]any{
		"name":      key.Name,
		"prefix":    key.Prefix,
		"role":      key.Role,
		"expiresAt": key.ExpiresAt,
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":           true,
		"key":          key,
		"plaintextKey": plaintext,
	})
}

func (s *Server) deleteMCPKey(w http.ResponseWriter, r *http.Request) {
	keyID := strings.TrimSpace(r.PathValue("keyID"))
	deleted, found, err := s.mcpKeys.Delete(r.Context(), keyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "API key not found"})
		return
	}
	s.recordAudit(r, actor(r), "mcp.key.delete", deleted.ID, map[string]any{
		"name":   deleted.Name,
		"prefix": deleted.Prefix,
		"role":   deleted.Role,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
