package api

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"
)

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	metrics := s.engine.Metrics()
	batchPending, batchDropped, batchFailures := 0, 0, 0
	if s.state != nil && s.state.batch != nil {
		batchPending, batchDropped, batchFailures = s.state.batch.Stats()
	}
	var nbStatus any
	if s.northboundPublisher != nil {
		nbStatus = s.northboundPublisher.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"uptimeSec":   int(time.Since(s.startedAt).Seconds()),
		"acquisition": metrics,
		"storage": func() map[string]any {
			if s.storageMgr == nil {
				return map[string]any{"state": "disabled", "queued": 0, "written": 0, "dropped": 0, "sinks": []any{}}
			}
			status := s.storageMgr.AggregateStatus()
			return map[string]any{"state": status.State, "queued": status.Queued, "written": status.Written, "dropped": status.Dropped, "error": status.Error, "sinks": s.storageMgr.ListStatuses()}
		}(),
		"batch": map[string]any{
			"pending":  batchPending,
			"dropped":  batchDropped,
			"failures": batchFailures,
		},
		"northbound": nbStatus,
		"websocket": map[string]any{
			"clients": s.ws.clientCount(),
			"dropped": s.ws.dropped.Load(),
		},
	})
}

func promEscapeLabel(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return strings.ReplaceAll(v, `"`, `\"`)
}

func (s *Server) prometheusMetrics(w http.ResponseWriter, _ *http.Request) {
	acquisitionMetrics := s.engine.Metrics()
	storageQueued, storageWritten, storageDropped := 0, 0, 0
	if s.storageMgr != nil {
		status := s.storageMgr.AggregateStatus()
		storageQueued, storageWritten, storageDropped = status.Queued, status.Written, status.Dropped
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	f := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

	f("# HELP factorybridge_process_uptime_seconds Gateway process uptime in seconds.\n# TYPE factorybridge_process_uptime_seconds gauge\nfactorybridge_process_uptime_seconds %.3f\n", time.Since(s.startedAt).Seconds())
	f("# HELP factorybridge_acquisition_samples_total Samples published by acquisition drivers.\n# TYPE factorybridge_acquisition_samples_total counter\nfactorybridge_acquisition_samples_total %d\n", acquisitionMetrics.SamplesTotal)
	f("# HELP factorybridge_acquisition_status_updates_total Channel status updates received.\n# TYPE factorybridge_acquisition_status_updates_total counter\nfactorybridge_acquisition_status_updates_total %d\n", acquisitionMetrics.StatusUpdates)
	f("# HELP factorybridge_acquisition_channels Current channel count by state.\n# TYPE factorybridge_acquisition_channels gauge\n")
	f("factorybridge_acquisition_channels{state=\"online\"} %d\n", acquisitionMetrics.Online)
	f("factorybridge_acquisition_channels{state=\"offline\"} %d\n", acquisitionMetrics.Offline)
	f("factorybridge_acquisition_channels{state=\"connecting\"} %d\n", acquisitionMetrics.Connecting)
	f("factorybridge_acquisition_channels{state=\"disabled\"} %d\n", acquisitionMetrics.Disabled)
	f("factorybridge_acquisition_channels{state=\"error\"} %d\n", acquisitionMetrics.Error)
	f("factorybridge_acquisition_channels{state=\"unknown\"} %d\n", acquisitionMetrics.Unknown)
	f("# HELP factorybridge_acquisition_offline_transitions_total Offline transitions observed.\n# TYPE factorybridge_acquisition_offline_transitions_total counter\nfactorybridge_acquisition_offline_transitions_total %d\n", acquisitionMetrics.OfflineTransitions)
	f("# HELP factorybridge_acquisition_recoveries_total Offline to online recoveries observed.\n# TYPE factorybridge_acquisition_recoveries_total counter\nfactorybridge_acquisition_recoveries_total %d\n", acquisitionMetrics.Recoveries)
	f("# HELP factorybridge_acquisition_reconnects_total Reconnect recoveries observed after an offline state.\n# TYPE factorybridge_acquisition_reconnects_total counter\nfactorybridge_acquisition_reconnects_total %d\n", acquisitionMetrics.Recoveries)
	f("# HELP factorybridge_acquisition_latency_ms_total Sum of successful acquisition latency in milliseconds.\n# TYPE factorybridge_acquisition_latency_ms_total counter\nfactorybridge_acquisition_latency_ms_total %d\n", acquisitionMetrics.LatencyTotalMs)
	f("# HELP factorybridge_acquisition_latency_samples_total Successful acquisition latency samples.\n# TYPE factorybridge_acquisition_latency_samples_total counter\nfactorybridge_acquisition_latency_samples_total %d\n", acquisitionMetrics.LatencySamples)
	f("# HELP factorybridge_acquisition_last_latency_ms Last successful acquisition latency in milliseconds.\n# TYPE factorybridge_acquisition_last_latency_ms gauge\nfactorybridge_acquisition_last_latency_ms %d\n", acquisitionMetrics.LastLatencyMs)

	// Per-channel labeled acquisition metrics
	statuses := s.engine.Statuses()
	statusByID := make(map[string]string, len(statuses))
	for _, st := range statuses {
		statusByID[st.ID] = st.State
	}
	chStats := s.engine.ChannelStats()
	cfgChannels := s.cfg().Channels
	if len(cfgChannels) > 0 {
		f("# HELP factorybridge_channel_up Channel online state (1=online, 0=otherwise).\n# TYPE factorybridge_channel_up gauge\n")
		for _, ch := range cfgChannels {
			up := 0
			if statusByID[ch.ID] == "online" {
				up = 1
			}
			f("factorybridge_channel_up{channel_id=\"%s\",name=\"%s\",protocol=\"%s\"} %d\n",
				promEscapeLabel(ch.ID), promEscapeLabel(ch.Name), promEscapeLabel(ch.Protocol), up)
		}
		f("# HELP factorybridge_channel_samples_total Samples collected per channel.\n# TYPE factorybridge_channel_samples_total counter\n")
		for _, ch := range cfgChannels {
			st := chStats[ch.ID]
			f("factorybridge_channel_samples_total{channel_id=\"%s\",name=\"%s\",protocol=\"%s\"} %d\n",
				promEscapeLabel(ch.ID), promEscapeLabel(ch.Name), promEscapeLabel(ch.Protocol), st.Samples)
		}
		f("# HELP factorybridge_channel_errors_total Poll/read errors per channel.\n# TYPE factorybridge_channel_errors_total counter\n")
		for _, ch := range cfgChannels {
			st := chStats[ch.ID]
			f("factorybridge_channel_errors_total{channel_id=\"%s\",name=\"%s\",protocol=\"%s\"} %d\n",
				promEscapeLabel(ch.ID), promEscapeLabel(ch.Name), promEscapeLabel(ch.Protocol), st.Errors)
		}
		f("# HELP factorybridge_channel_avg_cycle_ms Average poll cycle duration in milliseconds per channel.\n# TYPE factorybridge_channel_avg_cycle_ms gauge\n")
		for _, ch := range cfgChannels {
			st := chStats[ch.ID]
			f("factorybridge_channel_avg_cycle_ms{channel_id=\"%s\",name=\"%s\",protocol=\"%s\"} %.2f\n",
				promEscapeLabel(ch.ID), promEscapeLabel(ch.Name), promEscapeLabel(ch.Protocol), st.AvgCycleMs)
		}
	}

	// Storage / multi-TSDB metrics (global + per-sink)
	f("# HELP factorybridge_storage_queue_items Current storage queue size.\n# TYPE factorybridge_storage_queue_items gauge\nfactorybridge_storage_queue_items %d\n", storageQueued)
	f("# HELP factorybridge_storage_written_total Storage writes completed.\n# TYPE factorybridge_storage_written_total counter\nfactorybridge_storage_written_total %d\n", storageWritten)
	f("# HELP factorybridge_storage_dropped_total Storage items dropped.\n# TYPE factorybridge_storage_dropped_total counter\nfactorybridge_storage_dropped_total %d\n", storageDropped)
	if s.storageMgr != nil {
		sinks := s.storageMgr.ListStatuses()
		if len(sinks) > 0 {
			f("# HELP factorybridge_storage_sink_up Storage sink online state (1=online, 0=otherwise).\n# TYPE factorybridge_storage_sink_up gauge\n")
			for _, sk := range sinks {
				up := 0
				if sk.State == "online" {
					up = 1
				}
				f("factorybridge_storage_sink_up{sink_id=\"%s\",driver=\"%s\"} %d\n", promEscapeLabel(sk.ID), promEscapeLabel(sk.Driver), up)
			}
			f("# HELP factorybridge_storage_sink_queue_items Current outbox queue size per storage sink.\n# TYPE factorybridge_storage_sink_queue_items gauge\n")
			for _, sk := range sinks {
				f("factorybridge_storage_sink_queue_items{sink_id=\"%s\",driver=\"%s\"} %d\n", promEscapeLabel(sk.ID), promEscapeLabel(sk.Driver), sk.Queued)
			}
			f("# HELP factorybridge_storage_sink_written_total Total writes completed per storage sink.\n# TYPE factorybridge_storage_sink_written_total counter\n")
			for _, sk := range sinks {
				f("factorybridge_storage_sink_written_total{sink_id=\"%s\",driver=\"%s\"} %d\n", promEscapeLabel(sk.ID), promEscapeLabel(sk.Driver), sk.Written)
			}
			f("# HELP factorybridge_storage_sink_dropped_total Total items dropped per storage sink.\n# TYPE factorybridge_storage_sink_dropped_total counter\n")
			for _, sk := range sinks {
				f("factorybridge_storage_sink_dropped_total{sink_id=\"%s\",driver=\"%s\"} %d\n", promEscapeLabel(sk.ID), promEscapeLabel(sk.Driver), sk.Dropped)
			}
		}
	}

	// SQLite state batch writer metrics
	batchPending, batchDropped, batchFailures, batchIsolated := 0, 0, 0, 0
	if s.state != nil && s.state.batch != nil {
		batchPending, batchDropped, batchFailures = s.state.batch.Stats()
		batchIsolated = s.state.batch.Isolated()
	}
	f("# HELP factorybridge_db_batch_pending Pending SQLite batch write operations.\n# TYPE factorybridge_db_batch_pending gauge\nfactorybridge_db_batch_pending %d\n", batchPending)
	f("# HELP factorybridge_db_batch_dropped_total SQLite batch write operations dropped.\n# TYPE factorybridge_db_batch_dropped_total counter\nfactorybridge_db_batch_dropped_total %d\n", batchDropped)
	f("# HELP factorybridge_db_batch_failures_total SQLite batch flush errors.\n# TYPE factorybridge_db_batch_failures_total counter\nfactorybridge_db_batch_failures_total %d\n", batchFailures)
	f("# HELP factorybridge_db_batch_isolated_total Poison-pill SQL statements isolated from batch commits.\n# TYPE factorybridge_db_batch_isolated_total counter\nfactorybridge_db_batch_isolated_total %d\n", batchIsolated)

	// Northbound Sparkplug B metrics
	nbConnected, nbQueued, nbPublished, nbDropped := 0, 0, 0, 0
	if s.northboundPublisher != nil {
		nb := s.northboundPublisher.Status()
		if nb.Connected {
			nbConnected = 1
		}
		nbQueued, nbPublished, nbDropped = nb.Queued, nb.Published, nb.Dropped
	}
	f("# HELP factorybridge_northbound_connected Northbound MQTT broker connection status (1=connected, 0=disconnected).\n# TYPE factorybridge_northbound_connected gauge\nfactorybridge_northbound_connected %d\n", nbConnected)
	f("# HELP factorybridge_northbound_queued_messages Northbound offline queue size.\n# TYPE factorybridge_northbound_queued_messages gauge\nfactorybridge_northbound_queued_messages %d\n", nbQueued)
	f("# HELP factorybridge_northbound_published_total Northbound messages published.\n# TYPE factorybridge_northbound_published_total counter\nfactorybridge_northbound_published_total %d\n", nbPublished)
	f("# HELP factorybridge_northbound_dropped_total Northbound messages dropped.\n# TYPE factorybridge_northbound_dropped_total counter\nfactorybridge_northbound_dropped_total %d\n", nbDropped)

	// WebSocket & Go runtime metrics
	f("# HELP factorybridge_websocket_clients Active WebSocket clients.\n# TYPE factorybridge_websocket_clients gauge\nfactorybridge_websocket_clients %d\n", s.ws.clientCount())
	f("# HELP factorybridge_websocket_dropped_total Messages dropped because a WebSocket client's send buffer was full.\n# TYPE factorybridge_websocket_dropped_total counter\nfactorybridge_websocket_dropped_total %d\n", s.ws.dropped.Load())

	// TLS certificate expiry gauge (when HTTPS is active)
	if s.tlsCertExpiry != nil {
		if secs, ok := s.tlsCertExpiry(); ok {
			f("# HELP factorybridge_tls_cert_expiry_seconds Seconds remaining until the active TLS server certificate expires.\n# TYPE factorybridge_tls_cert_expiry_seconds gauge\nfactorybridge_tls_cert_expiry_seconds %.0f\n", secs)
		}
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	f("# HELP factorybridge_go_goroutines Number of active goroutines.\n# TYPE factorybridge_go_goroutines gauge\nfactorybridge_go_goroutines %d\n", runtime.NumGoroutine())
	f("# HELP factorybridge_go_mem_alloc_bytes Allocated heap bytes.\n# TYPE factorybridge_go_mem_alloc_bytes gauge\nfactorybridge_go_mem_alloc_bytes %d\n", mem.Alloc)
	f("# HELP factorybridge_go_mem_sys_bytes Total bytes obtained from OS.\n# TYPE factorybridge_go_mem_sys_bytes gauge\nfactorybridge_go_mem_sys_bytes %d\n", mem.Sys)
}
