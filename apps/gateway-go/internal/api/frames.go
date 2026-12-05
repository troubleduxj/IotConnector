package api

import (
	"net/http"
	"strconv"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
)

// channelFrames 返回通道最近的收发报文（只读，不修改状态）。?limit=1..200（默认 100），?dir=TX|RX。
func (s *Server) channelFrames(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	q := r.URL.Query()
	limit := 100
	if value, err := strconv.Atoi(q.Get("limit")); err == nil && value > 0 {
		limit = min(value, 200)
	}
	dir := q.Get("dir")
	if dir != "TX" && dir != "RX" {
		dir = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "frames": acquisition.Frames(id, limit, dir)})
}

// clearChannelFrames 清空指定通道的捕获报文（DELETE 语义，要求 operator）。
func (s *Server) clearChannelFrames(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("channelID")
	acquisition.ClearFrames(id)
	s.recordAudit(r, actor(r), "channel.frames.clear", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "frames": []acquisition.Frame{}})
}

func notImplemented(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{"ok": false, "error": "not implemented"})
}
