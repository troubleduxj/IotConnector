package api

import (
	"encoding/json"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/audit"
)

const maxTrackedFailureClients = 4096

// maxRequestBodyBytes 是普通 API 请求体上限。脚本接口自身另有 256 KiB 限制，
// 配置导入、配方等最大的合法请求也远小于 1 MiB。
const maxRequestBodyBytes = 1 << 20

// originAllowed 判断浏览器来源是否可信：无 Origin（非浏览器客户端）、与本服务同源、
// 或在 CORS 白名单中。用于拒绝跨站写请求（CSRF）和跨站 WebSocket 握手。
func (s *Server) originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if _, ok := s.cors[origin]; ok {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // 包括 "null" 来源（沙箱 iframe、file://）
	}
	if s.devMode && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		return true
	}
	return strings.EqualFold(u.Host, r.Host)
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// hasJSONBody 检查带请求体的写请求是否声明为 JSON。浏览器跨站"简单请求"只能发
// text/plain、表单等类型，不经预检；强制 application/json 可让这类请求无法到达处理函数。
func hasJSONBody(r *http.Request) bool {
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		return true // 无请求体，如 logout、连接测试
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		}
		if !isSafeMethod(r.Method) {
			if !s.originAllowed(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "origin not allowed"})
				return
			}
			if !hasJSONBody(r) {
				writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"ok": false, "error": "content-type must be application/json"})
				return
			}
		}
		origin := r.Header.Get("Origin")
		_, allowed := s.cors[origin]
		if !allowed && origin != "" && s.devMode {
			allowed = s.originAllowed(r)
		}
		if origin != "" {
			if !allowed {
				if r.Method == http.MethodOptions {
					writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "origin not allowed"})
					return
				}
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Session-Id, MCP-Protocol-Version")
				w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, MCP-Protocol-Version")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Add("Vary", "Origin")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withClientAllowlist 按 TCP 对端地址判断，不信任 X-Forwarded-For（网关前没有可信代理时该头可伪造）。
func (s *Server) withClientAllowlist(next http.Handler) http.Handler {
	if len(s.allowedClients) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr, err := netip.ParseAddr(s.clientKey(r))
		allowed := false
		if err == nil {
			addr = addr.Unmap()
			for _, prefix := range s.allowedClients {
				if prefix.Contains(addr) {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "client address not allowed"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) clientKey(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	if r.RemoteAddr == "" {
		return "unknown"
	}
	return r.RemoteAddr
}

func (s *Server) rateLimited(r *http.Request) bool {
	key := s.clientKey(r)
	s.limiterMu.Lock()
	defer s.limiterMu.Unlock()
	failure, ok := s.failures[key]
	return ok && time.Since(failure.started) < s.failureWindow && failure.count >= s.failureLimit
}

func (s *Server) recordAuthFailure(r *http.Request) {
	key := s.clientKey(r)
	s.limiterMu.Lock()
	defer s.limiterMu.Unlock()
	failure := s.failures[key]
	if failure.started.IsZero() || time.Since(failure.started) >= s.failureWindow {
		failure = authFailure{started: time.Now()}
	}
	// 失败计数表按来源 IP 增长，超过上限时清掉已过窗口的条目，防止被随机来源撑大。
	if len(s.failures) >= maxTrackedFailureClients {
		for k, v := range s.failures {
			if time.Since(v.started) >= s.failureWindow {
				delete(s.failures, k)
			}
		}
	}
	failure.count++
	s.failures[key] = failure
}

func (s *Server) clearAuthFailure(r *http.Request) {
	s.limiterMu.Lock()
	delete(s.failures, s.clientKey(r))
	s.limiterMu.Unlock()
}

func (s *Server) recordWrite(r *http.Request, tagID string, value acquisition.Value, writeErr error) {
	s.recordWriteBy(actor(r), tagID, value, writeErr)
}

// recordAudit 写一条审计事件；失败只记日志，不影响业务结果。
func (s *Server) recordAudit(r *http.Request, who, action, target string, detail map[string]any) {
	if s.audit == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["ip"] = s.clientKey(r)
	if err := s.audit.Record(audit.Event{Actor: who, Action: action, Target: target, Detail: detail}); err != nil {
		log.Printf("audit write failed: %v", err)
	}
}

func (s *Server) recordWriteBy(who, tagID string, value acquisition.Value, writeErr error) {
	if s.audit == nil {
		return
	}
	detail := map[string]any{"value": value}
	if writeErr != nil {
		detail["error"] = writeErr.Error()
	}
	if err := s.audit.Record(audit.Event{
		Actor:  who,
		Action: "tag.write",
		Target: tagID,
		Detail: detail,
	}); err != nil {
		// A failed audit write must be visible to the caller's logs, but should
		// not turn a successful device write into a false device failure.
		log.Printf("audit write failed: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
