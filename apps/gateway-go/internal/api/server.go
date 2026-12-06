package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/acquisition"
	"github.com/factorybridge/iotconnector/gateway-go/internal/audit"
	"github.com/factorybridge/iotconnector/gateway-go/internal/auth"
	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/mcp"
	"github.com/factorybridge/iotconnector/gateway-go/internal/northbound"
	"github.com/factorybridge/iotconnector/gateway-go/internal/shadow"
	"github.com/factorybridge/iotconnector/gateway-go/internal/storage"
)

type Server struct {
	startedAt           time.Time
	cfgPtr              atomic.Pointer[config.Config]
	engine              *acquisition.Engine
	credentials         map[string]Role
	users               *auth.UserStore
	devMode             bool
	web                 http.Handler
	wsTickets           *wsTicketStore
	liveBatch           *sampleBatcher
	allowedClients      []netip.Prefix
	closeWeb            func() error
	devNoAuth           bool
	listenPort          int
	audit               *audit.Logger
	cors                map[string]struct{}
	routePoliciesMu     sync.RWMutex
	routePolicies       map[string]access
	limiterMu           sync.Mutex
	failures            map[string]authFailure
	failureLimit        int
	failureWindow       time.Duration
	ws                  *wsHub
	configStore         *config.Store
	configMu            sync.RWMutex
	state               *stateStore
	historyStore        *historyStore
	alarms              *alarmManager
	storage             *storage.Writer
	storageMgr          *storage.Manager
	taskEngine          *storageTaskEngine
	northboundPublisher *northbound.Publisher
	shadowStore         *shadow.Store
	shadowMu            sync.Mutex
	shadowTimer         *time.Timer
	channelStateMu      sync.Mutex
	channelStates       map[string]string
	recipeDlMu          sync.Mutex
	recipeDownloadsMem  []recipeDownload
	scriptEngine        *scriptEngine
	mcpKeys             *mcpKeyStore
	mcpServer           *mcp.Server
	mcpLimiter          *mcpRateLimiter
	tlsCertExpiry       func() (float64, bool)
	// runtime 负责采集样本的分发（F6），HTTP 处理函数不再直接参与。
	runtime *Runtime
}

type SecurityOptions struct {
	Token         string // Backward-compatible operator token.
	ViewerToken   string
	OperatorToken string
	AdminToken    string
	// Users 为空时只能用静态令牌访问（测试与无人值守场景）；生产由 run 命令打开 SQLite 后传入。
	Users *auth.UserStore
	// AllowedClients 非空时只接受这些网段的连接（含页面、API、WebSocket），其余 403（F2）。
	AllowedClients []netip.Prefix
	// WebDir 是控制台构建产物目录；存在 index.html 时网关同端口托管页面（F1）。
	WebDir string
	// DevMode 放行 http://localhost:* 与 http://127.0.0.1:* 来源（Vite 开发服务器），
	// 并在 /api/system/info 与 /api/auth/me 中标明。绑定地址由 run 命令强制为回环。
	DevMode bool
	// DevNoAuth 仅开发模式可用：所有请求按 admin 处理。
	DevNoAuth bool
	// StateDB/State 为空时历史与告警只保留在内存（测试）。HistoryFile 是旧 history.jsonl，首次启动导入。
	StateDB       *db.DB
	State         *db.Batch
	HistoryFile   string
	Audit          *audit.Logger
	ConfigStore    *config.Store
	Storage        *storage.Writer
	StorageManager *storage.Manager
	ShadowFile     string
	CORSOrigins       []string
	ListenPort        int
	FailureLimit      int
	FailureWindow     time.Duration
	TLSCertExpiryFunc func() (float64, bool)
}

type Role = auth.Role

const (
	RoleViewer   = auth.RoleViewer
	RoleOperator = auth.RoleOperator
	RoleEngineer = auth.RoleEngineer
	RoleAdmin    = auth.RoleAdmin
)

type authFailure struct {
	started time.Time
	count   int
}

func NewServer(cfg config.Config, engine *acquisition.Engine) *Server {
	return NewServerWithOptions(cfg, engine, SecurityOptions{})
}

func NewServerWithSecurity(cfg config.Config, engine *acquisition.Engine, authToken string, auditLog *audit.Logger) *Server {
	return NewServerWithOptions(cfg, engine, SecurityOptions{Token: authToken, Audit: auditLog})
}

func NewServerWithOptions(cfg config.Config, engine *acquisition.Engine, options SecurityOptions) *Server {
	origins := make(map[string]struct{}, len(options.CORSOrigins))
	for _, origin := range options.CORSOrigins {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			origins[trimmed] = struct{}{}
		}
	}
	if options.FailureLimit <= 0 {
		options.FailureLimit = 5
	}
	if options.FailureWindow <= 0 {
		options.FailureWindow = time.Minute
	}
	credentials := make(map[string]Role)
	if options.ViewerToken != "" {
		credentials[options.ViewerToken] = RoleViewer
	}
	if options.Token != "" {
		credentials[options.Token] = RoleOperator
	}
	if options.OperatorToken != "" {
		credentials[options.OperatorToken] = RoleOperator
	}
	if options.AdminToken != "" {
		credentials[options.AdminToken] = RoleAdmin
	}
	var state *stateStore
	if options.StateDB != nil && options.State != nil {
		state = &stateStore{db: options.StateDB, batch: options.State}
	}
	if options.StateDB != nil {
		acquisition.SetRDBCursorStore(&sqliteRDBCursorStore{db: options.StateDB})
		acquisition.SetHTTPCursorStore(&sqliteHTTPCursorStore{db: options.StateDB})
	}
	if options.ConfigStore != nil && strings.TrimSpace(options.ConfigStore.Dir) != "" {
		acquisition.SetOPCUACertDir(filepath.Join(options.ConfigStore.Dir, "certs", "opcua"))
	}
	server := &Server{
		startedAt: time.Now(), engine: engine, credentials: credentials, audit: options.Audit,
		users: options.Users, devMode: options.DevMode || options.DevNoAuth, devNoAuth: options.DevNoAuth,
		listenPort:    options.ListenPort,
		cors:          origins,
		routePolicies: make(map[string]access),
		failures:      make(map[string]authFailure),
		failureLimit:  options.FailureLimit, failureWindow: options.FailureWindow,
		configStore:  options.ConfigStore,
		state:        state,
		historyStore: newHistoryStore(state, options.HistoryFile),
		alarms:       newAlarmManager(cfg.Raw["alarms"]),
		storage:      options.Storage,
		storageMgr:    options.StorageManager,
		shadowStore:   newShadowStore(options),
		tlsCertExpiry: options.TLSCertExpiryFunc,
	}
	if server.storageMgr == nil {
		var envBoot *storage.SinkConfig
		var legacyQ, legacyAQ string
		var maxQ int
		if options.Storage != nil {
			wc := options.Storage.ConfigCopy()
			envBoot = storage.EnvSinkFromWriterConfig(wc)
			legacyQ, legacyAQ, maxQ = wc.QueueFile, wc.AlarmQueueFile, wc.MaxQueue
		}
		server.storageMgr = storage.NewManager(storage.ManagerOptions{
			Deps:                 storage.RuntimeDeps{StateDB: options.StateDB, State: options.State},
			Initial:              storage.SinkConfigsFromRaw(cfg.Raw["databases"]),
			EnvBootstrap:         envBoot,
			LegacyQueueFile:      legacyQ,
			LegacyAlarmQueueFile: legacyAQ,
			DefaultMaxQueue:      maxQ,
		})
	}
	initial := cfg.Clone()
	server.cfgPtr.Store(&initial)
	server.web, server.closeWeb = newWebHandler(options.WebDir)
	server.allowedClients = options.AllowedClients
	server.alarms.state = state
	server.alarms.history = state.loadAlarmHistory(context.Background(), alarmHistoryLimit)
	server.ws = newWSHub()
	server.liveBatch = newSampleBatcher(server.ws)
	server.wsTickets = newWSTicketStore()
	server.alarms.onEvent = func(event alarmEvent) {
		server.ws.broadcast(map[string]any{"type": "alarm", "event": event}, true)
		server.dispatchNotification(event)
		if server.storageMgr != nil {
			server.storageMgr.EnqueueAlarm(storage.AlarmEvent{ID: event.ID, RuleID: event.RuleID, TagID: event.TagID, TagName: event.TagName, Channel: event.Channel, State: event.State, Kind: event.Kind, Threshold: event.Threshold, Value: event.Value, Timestamp: event.TS, Message: event.Message})
		}
	}
	server.taskEngine = newStorageTaskEngine(server)
	server.scriptEngine = newScriptEngine(server)
	server.scriptEngine.configure()
	server.mcpKeys = newMCPKeyStore(options.StateDB)
	server.mcpServer = server.buildMCPServer()
	server.mcpLimiter = newMCPRateLimiter()
	server.runtime = &Runtime{server: server}
	engine.SetOnSample(server.runtime.onSample)
	engine.SetOnStatus(func(status acquisition.ChannelStatus) {
		server.ws.broadcast(map[string]any{"type": "channel-status", "status": status}, false)
		server.channelStateMu.Lock()
		if server.channelStates == nil {
			server.channelStates = make(map[string]string)
		}
		prev := server.channelStates[status.ID]
		server.channelStates[status.ID] = status.State
		server.channelStateMu.Unlock()
		if server.northboundPublisher != nil && prev != status.State {
			if status.State == "offline" && prev == "online" {
				go server.northboundPublisher.PublishDeviceDeath(status.ID)
			} else if status.State == "online" && prev == "offline" {
				go server.northboundPublisher.PublishDeviceBirth(status.ID)
			}
		}
	})
	return server
}

func (s *Server) AttachNorthbound(publisher *northbound.Publisher) { s.northboundPublisher = publisher }

func (s *Server) SetShadowDesiredByName(name string, value any, by string) {
	for _, tag := range s.cfg().Tags {
		if tag.Name == name {
			s.shadowStore.SetDesired(tag.ID, value, by)
			s.scheduleShadowPublish()
			return
		}
	}
}

func (s *Server) scheduleShadowPublish() {
	s.shadowMu.Lock()
	defer s.shadowMu.Unlock()
	if s.northboundPublisher == nil || s.shadowTimer != nil {
		return
	}
	s.shadowTimer = time.AfterFunc(3*time.Second, func() {
		s.shadowMu.Lock()
		s.shadowTimer = nil
		s.shadowMu.Unlock()
		if s.northboundPublisher != nil {
			s.northboundPublisher.PublishShadow(s.shadowSnapshot())
		}
	})
}

func (s *Server) shadowSnapshot() []map[string]any {
	entries := s.shadowStore.Snapshot()
	result := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		for _, tag := range s.cfg().Tags {
			if tag.ID != entry.TagID {
				continue
			}
			item := map[string]any{"tagId": tag.ID, "name": tag.Name, "channel": tag.ChannelID}
			if entry.Reported != nil {
				item["reported"] = entry.Reported
			}
			if entry.Desired != nil {
				item["desired"] = entry.Desired
			}
			pending := entry.Desired != nil && (entry.Reported == nil || !reflect.DeepEqual(entry.Desired.Value, entry.Reported.Value))
			if pending {
				item["state"] = "pending"
			} else {
				item["state"] = "reported"
			}
			result = append(result, item)
			break
		}
	}
	return result
}

// cfg 返回当前已发布的配置。返回值只读：不得修改其中的切片或 map，
// 修改一律经 commitConfigLocked。读取方不需要持有 configMu。
func (s *Server) cfg() *config.Config { return s.cfgPtr.Load() }

// commitConfigLocked 以写时复制方式修改配置：复制当前版本、在副本上修改、保存，
// 保存成功后才发布。调用方须持有 configMu，以串行化并发写入。
func (s *Server) commitConfigLocked(update func(*config.Config)) (*config.Config, error) {
	next := s.cfg().Clone()
	if next.Raw == nil {
		next.Raw = map[string]any{}
	}
	update(&next)
	if s.configStore != nil {
		if err := s.configStore.SaveAs(next, "api"); err != nil {
			return s.cfg(), err
		}
	}
	s.cfgPtr.Store(&next)
	return &next, nil
}

// commitRawLocked 替换 Raw 中的一个顶层键并保存。调用方须持有 configMu。
func (s *Server) commitRawLocked(key string, value any) error {
	_, err := s.commitConfigLocked(func(c *config.Config) { c.Raw[key] = value })
	return err
}

func (s *Server) persistConfigLocked(update func(*config.Config)) error {
	return s.persistConfigIfChangedLocked(func(cfg *config.Config) bool {
		update(cfg)
		return true
	})
}

func (s *Server) persistConfigIfChangedLocked(update func(*config.Config) bool) error {
	next := s.cfg().Clone()
	if next.Raw == nil {
		next.Raw = map[string]any{}
	}
	if !update(&next) {
		return nil
	}
	if s.configStore != nil {
		if err := s.configStore.SaveAs(next, "api"); err != nil {
			return err
		}
	}
	s.cfgPtr.Store(&next)
	return s.applyRuntimeConfig(next)
}

// applyRuntimeConfig 把已保存的配置应用到采集引擎和北向发布（C5）：
// 只重启有变化的通道；北向点表随之更新，连接参数变化时重连。
func (s *Server) applyRuntimeConfig(next config.Config) error {
	channels, tags := engineChannels(next), engineTags(next)
	var err error
	if s.engine != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var restarted []string
		restarted, err = s.engine.Apply(ctx, channels, tags)
		cancel()
		if len(restarted) > 0 {
			slog.Info("channels restarted after config change", "channels", restarted)
		}
	}
	if s.northboundPublisher != nil {
		s.northboundPublisher.SetModel(channels, tags)
		s.northboundPublisher.Reconfigure(northbound.ConfigFromRaw(next.Raw["northbound"]))
	}
	if s.storageMgr != nil {
		_ = s.storageMgr.Reconfigure(context.Background(), storage.SinkConfigsFromRaw(next.Raw["databases"]))
	}
	return err
}

func engineChannels(cfg config.Config) []acquisition.Channel {
	channels := make([]acquisition.Channel, 0, len(cfg.Channels))
	for _, channel := range cfg.Channels {
		channels = append(channels, acquisition.Channel{ID: channel.ID, Protocol: channel.Protocol, Host: channel.Host, Port: channel.Port, Enabled: channel.Enabled, PollIntervalMs: channel.PollIntervalMs, Params: channel.Params})
	}
	return channels
}

func engineTags(cfg config.Config) []acquisition.Tag {
	tags := make([]acquisition.Tag, 0, len(cfg.Tags))
	for _, tag := range cfg.Tags {
		tags = append(tags, acquisition.Tag{
			ID: tag.ID, ChannelID: tag.ChannelID, Name: tag.Name, Address: tag.Address,
			DataType: tag.DataType, Scale: tag.Scale, Offset: tag.Offset,
			EngMin: tag.EngMin, EngMax: tag.EngMax,
		})
	}
	return tags
}

// Close 释放服务器持有的后台协程与资源（静态文件目录句柄、定时任务、脚本调度器、影子延迟定时器）。
func (s *Server) Close() error {
	s.liveBatch.stop()
	if s.scriptEngine != nil {
		s.scriptEngine.stop()
	}
	if s.taskEngine != nil {
		s.taskEngine.close()
	}
	if s.storageMgr != nil {
		_ = s.storageMgr.Close()
	}
	s.shadowMu.Lock()
	if s.shadowTimer != nil {
		s.shadowTimer.Stop()
		s.shadowTimer = nil
	}
	s.shadowMu.Unlock()
	if s.closeWeb != nil {
		return s.closeWeb()
	}
	return nil
}

// WebEnabled 报告是否在托管控制台页面。
func (s *Server) WebEnabled() bool { return s.web != nil }
