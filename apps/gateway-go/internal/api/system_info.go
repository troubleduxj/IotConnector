package api

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
	"github.com/factorybridge/iotconnector/gateway-go/internal/version"
)

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "password login is not configured"})
		return
	}
	// 按客户端 IP 限速（账号级锁定另由用户库负责）。
	if s.rateLimited(r) {
		w.Header().Set("Retry-After", strconv.Itoa(int(s.failureWindow.Seconds())))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "too many authentication failures"})
		return
	}
	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Username == "" || request.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "username and password required"})
		return
	}
	token, p, err := s.users.Login(r.Context(), request.Username, request.Password, s.clientKey(r), r.UserAgent())
	if err != nil {
		s.recordAuthFailure(r)
		s.recordAudit(r, request.Username, "auth.login", "", map[string]any{"ok": false})
		message := "invalid credentials"
		if errors.Is(err, auth.ErrLocked) {
			message = "account temporarily locked"
		} else if !errors.Is(err, auth.ErrInvalidCredentials) {
			log.Printf("login: %v", err)
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": message})
		return
	}
	s.clearAuthFailure(r)
	s.recordAudit(r, p.Username, "auth.login", "", map[string]any{"ok": true, "session": p.SessionID})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "token": token, "username": p.Username, "role": p.Role,
		"user":               map[string]any{"id": p.UserID, "username": p.Username, "role": p.Role},
		"mustChangePassword": p.MustChangePassword,
	})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	writeJSON(w, http.StatusOK, map[string]any{"id": p.UserID, "username": p.Username, "role": p.Role, "mustChangePassword": p.MustChangePassword, "devMode": s.devMode})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if s.users != nil {
		s.users.Logout(r.Context(), bearerToken(r))
	}
	s.recordAudit(r, actor(r), "auth.logout", "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	if s.users == nil || principal(r).UserID == "" || s.devNoAuth {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "password change requires a user session"})
		return
	}
	var request struct {
		CurrentPassword string `json:"currentPassword"`
		OldPassword     string `json:"oldPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON body"})
		return
	}
	current := request.CurrentPassword
	if current == "" {
		current = request.OldPassword
	}
	if err := s.users.ChangeOwnPassword(r.Context(), bearerToken(r), current, request.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.recordAudit(r, actor(r), "auth.password.change", principal(r).UserID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	storageStatus := map[string]any{"engine": "tdengine", "state": "disabled", "queued": 0, "written": 0, "dropped": 0}
	if s.storageMgr != nil {
		st := s.storageMgr.AggregateStatus()
		storageStatus = map[string]any{"engine": st.Engine, "state": st.State, "queued": st.Queued, "written": st.Written, "dropped": st.Dropped, "error": st.Error}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"uptimeSec": int(time.Since(s.startedAt).Seconds()),
		"channels":  len(s.cfg().Channels),
		"tags":      len(s.cfg().Tags),
		"storage":   storageStatus,
	})
}

func (s *Server) fullConfig(w http.ResponseWriter, r *http.Request) {
	current := s.cfg()
	var payload map[string]any
	if current.Raw != nil {
		payload, _ = redactSecrets(current.Raw).(map[string]any)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	payload["channels"] = redactChannels(current.Channels)
	tags := current.Tags
	if tags == nil {
		tags = []domain.Tag{}
	}
	payload["tags"] = tags
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) systemInfo(w http.ResponseWriter, r *http.Request) {
	storageStatus := storage.Status{Engine: "tdengine", State: "disabled"}
	storageURL, storageDB := "", ""
	sinksTotal, sinksOnline := 0, 0
	if s.storageMgr != nil {
		storageStatus = s.storageMgr.AggregateStatus()
		storageURL, storageDB = s.storageMgr.DefaultConfigSummary()
		storageURL = redactURLCredentials(storageURL)
		for _, st := range s.storageMgr.ListStatuses() {
			sinksTotal++
			if st.State == "online" {
				sinksOnline++
			}
		}
	}
	port := s.listenPort
	if port <= 0 && r.Host != "" {
		if _, p, err := net.SplitHostPort(r.Host); err == nil {
			port, _ = strconv.Atoi(p)
		}
	}
	scriptCount := 0
	if s.scriptEngine != nil {
		scriptCount = len(s.scriptEngine.scripts())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":          "FactoryBridge Go Gateway",
		"version":       version.Version,
		"port":          port,
		"devMode":       s.devMode,
		"devNoAuth":     s.devNoAuth,
		"build":         version.Info(),
		"startedAt":     s.startedAt,
		"uptimeSec":     int(time.Since(s.startedAt).Seconds()),
		"goVersion":     runtime.Version(),
		"platform":      runtime.GOOS + "/" + runtime.GOARCH,
		"channels":      len(s.cfg().Channels),
		"tags":          len(s.cfg().Tags),
		"schemaVersion": s.cfg().SchemaVersion,
		"storage":       map[string]any{"url": storageURL, "db": storageDB, "state": storageStatus.State, "queued": storageStatus.Queued, "written": storageStatus.Written, "dropped": storageStatus.Dropped, "sinksTotal": sinksTotal, "sinksOnline": sinksOnline},
		"counts": map[string]any{
			"channels":     len(s.cfg().Channels),
			"tags":         len(s.cfg().Tags),
			"alarms":       len(s.alarms.rulesSnapshot()),
			"storageTasks": len(s.storageTasksSnapshot()),
			"recipes":      len(s.recipesSnapshot()),
			"scripts":      scriptCount,
			"databases":    sinksTotal,
		},
	})
}

func (s *Server) dbTest(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil || s.storageMgr.DefaultSinkID() == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage is not configured"})
		return
	}
	report, err := s.storageMgr.TestSink(r.Context(), s.storageMgr.DefaultSinkID())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	result := map[string]any{"ok": report.OK, "latencyMs": report.LatencyMs, "steps": report.Steps}
	if !report.OK {
		result["error"] = report.Error
		writeJSON(w, http.StatusServiceUnavailable, result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) dbInit(w http.ResponseWriter, r *http.Request) {
	if s.storageMgr == nil || s.storageMgr.DefaultSinkID() == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "storage is not configured"})
		return
	}
	if err := s.storageMgr.InitSink(r.Context(), s.storageMgr.DefaultSinkID()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
