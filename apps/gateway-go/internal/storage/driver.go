package storage

import (
	"context"

	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

// Capabilities 声明一款时序库驱动所支持的功能，前端据此按能力显隐界面功能区。
type Capabilities struct {
	Read          bool `json:"read"`
	Snapshots     bool `json:"snapshots"`
	Alarms        bool `json:"alarms"`
	Retention     bool `json:"retention"`
	SchemaInspect bool `json:"schemaInspect"`
	QueryExplorer bool `json:"queryExplorer"`
	Purge         bool `json:"purge"`
}

// ParamFieldSpec 描述驱动配置表单中的一个字段，前端可直接渲染动态表单。
type ParamFieldSpec struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	LabelEn      string   `json:"labelEn"`
	Type         string   `json:"type"` // text | url | password | number | select
	Required     bool     `json:"required,omitempty"`
	Secret       bool     `json:"secret,omitempty"`
	Placeholder  string   `json:"placeholder,omitempty"`
	DefaultValue any      `json:"defaultValue,omitempty"`
	Options      []string `json:"options,omitempty"`
	HelpText     string   `json:"helpText,omitempty"`
	HelpTextEn   string   `json:"helpTextEn,omitempty"`
}

// QueryTemplate 提供给前端只读查询探查器的一键快捷模板。
type QueryTemplate struct {
	Label   string `json:"label"`
	LabelEn string `json:"labelEn"`
	Query   string `json:"query"`
}

// DriverDescriptor 描述一款已注册或规划中的时序库引擎。
type DriverDescriptor struct {
	Kind           string           `json:"kind"`
	DisplayName    string           `json:"displayName"`
	Category       string           `json:"category"` // tsdb | embedded | relational
	Description    string           `json:"description"`
	DescriptionEn  string           `json:"descriptionEn"`
	TargetLabel    string           `json:"targetLabel"`   // e.g. 超级表 / 表名、Measurement、时间序列路径
	TargetLabelEn  string           `json:"targetLabelEn"` // e.g. Table / STable, Measurement, Timeseries Path
	QueryLanguage  string           `json:"queryLanguage,omitempty"`
	QueryTemplates []QueryTemplate  `json:"queryTemplates,omitempty"`
	Available      bool             `json:"available"`
	StageHint      string           `json:"stageHint,omitempty"`
	Capabilities   Capabilities     `json:"capabilities"`
	Fields         []ParamFieldSpec `json:"fields"`
	DefaultParams  map[string]any   `json:"defaultParams"`
}

// RoutingPolicy 定义数据源的实时点位、告警与历史查询角色。
type RoutingPolicy struct {
	// Mode: all（全量点位）| channels（按通道白名单）| rules_only（仅存储规则）| disabled（不写实时点位）
	Mode            string   `json:"mode"`
	ChannelIDs      []string `json:"channelIds,omitempty"`
	WriteAlarms     bool     `json:"writeAlarms"`
	IsPrimaryReader bool     `json:"isPrimaryReader"`
}

// SinkConfig 是一个可热重载的数据源配置档案。
type SinkConfig struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Driver   string         `json:"driver"`
	Enabled  bool           `json:"enabled"`
	Source   string         `json:"source,omitempty"` // config | env | builtin
	ReadOnly bool           `json:"readOnly,omitempty"`
	Params   map[string]any `json:"params"`
	Routing  RoutingPolicy  `json:"routing"`
	MaxQueue int            `json:"maxQueue,omitempty"`
}

// RuntimeDeps 向驱动提供本地状态库等进程内依赖。
type RuntimeDeps struct {
	StateDB *db.DB
	State   *db.Batch
	DataDir string
}

// Point 是发送至时序库的一条标准遥测点位记录。
type Point struct {
	ID        int64   `json:"id"`
	TagID     string  `json:"tagId"`
	TagName   string  `json:"tagName"`
	Channel   string  `json:"channel"`
	DataType  string  `json:"dataType"`
	Value     float64 `json:"value"`
	Quality   int     `json:"quality"`
	StrVal    string  `json:"strVal,omitempty"`
	Timestamp int64   `json:"ts"`
}

// SnapshotField 是存储规则快照中的一列值。
type SnapshotField struct {
	Column   string `json:"column"`
	DataType string `json:"dataType"`
	Value    any    `json:"value"`
}

// SnapshotRecord 是存储规则触发时生成的结构化快照，由各驱动翻译为自身协议写入。
type SnapshotRecord struct {
	Table     string          `json:"table"`
	Timestamp int64           `json:"ts"`
	BatchID   string          `json:"batchId,omitempty"`
	Fields    []SnapshotField `json:"fields"`
}

// TestStep 表示连通性诊断中的一个分步骤结果（TCP/认证/库权限等）。
type TestStep struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	Detail    string `json:"detail,omitempty"`
}

// TestReport 是数据源分步连通性测试报告。
type TestReport struct {
	OK        bool       `json:"ok"`
	LatencyMs int64      `json:"latencyMs"`
	Version   string     `json:"version,omitempty"`
	Error     string     `json:"error,omitempty"`
	Steps     []TestStep `json:"steps"`
}

// TableInfo 描述时序库内的一张表、超级表或 Measurement 概览。
type TableInfo struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // stable | table | measurement | timeseries
	Rows      int64  `json:"rows"`
	Subtables int    `json:"subtables,omitempty"`
	Extra     string `json:"extra,omitempty"`
}

// SchemaOverview 描述数据源库表结构与容量概览。
type SchemaOverview struct {
	Database      string      `json:"database"`
	Engine        string      `json:"engine"`
	Version       string      `json:"version,omitempty"`
	RetentionDays int         `json:"retentionDays,omitempty"`
	SizeBytes     int64       `json:"sizeBytes,omitempty"`
	TableCount    int         `json:"tableCount"`
	SubtableCount int         `json:"subtableCount,omitempty"`
	Tables        []TableInfo `json:"tables"`
	Note          string      `json:"note,omitempty"`
}

// RetentionConfig 定义数据保留周期策略。
type RetentionConfig struct {
	KeepDays int `json:"keepDays"`
}

// QueryResult 为只读探查器返回的通用表格结果（Stage 3 使用）。
type QueryResult struct {
	Columns    []string `json:"columns"`
	Rows       [][]any  `json:"rows"`
	RowCount   int      `json:"rowCount"`
	Truncated  bool     `json:"truncated"`
	DurationMs int64    `json:"durationMs"`
}

// OutboxPreviewItem 用于界面预览队列中待补传的样本。
type OutboxPreviewItem struct {
	ID        int64   `json:"id"`
	TagID     string  `json:"tagId"`
	TagName   string  `json:"tagName"`
	Channel   string  `json:"channel"`
	DataType  string  `json:"dataType"`
	Value     float64 `json:"value"`
	Quality   string  `json:"quality"`
	StrVal    string  `json:"strVal,omitempty"`
	Timestamp int64   `json:"ts"`
}

// OutboxSnapshot 描述单个数据源的离线队列运行态势与队首预览。
type OutboxSnapshot struct {
	SinkID             string              `json:"sinkId"`
	Queued             int                 `json:"queued"`
	AlarmQueued        int                 `json:"alarmQueued"`
	MaxQueue           int                 `json:"maxQueue"`
	Written            int                 `json:"written"`
	Dropped            int                 `json:"dropped"`
	LastFlushAt        int64               `json:"lastFlushAt,omitempty"`
	LastFlushLatencyMs int64               `json:"lastFlushLatencyMs,omitempty"`
	LastError          string              `json:"lastError,omitempty"`
	Preview            []OutboxPreviewItem `json:"preview"`
}

// SinkStatus 是单个数据源的运行时健康、吞吐与积压快照。
type SinkStatus struct {
	ID                 string       `json:"id"`
	Name               string       `json:"name"`
	Driver             string       `json:"driver"`
	Source             string       `json:"source"`
	Enabled            bool         `json:"enabled"`
	ReadOnly           bool         `json:"readOnly,omitempty"`
	State              string       `json:"state"` // online | offline | disabled | degraded
	Endpoint           string       `json:"endpoint,omitempty"`
	Database           string       `json:"database,omitempty"`
	IsPrimaryReader    bool         `json:"isPrimaryReader"`
	RoutingMode        string       `json:"routingMode"`
	WriteAlarms        bool         `json:"writeAlarms"`
	Capabilities       Capabilities `json:"capabilities"`
	Queued             int          `json:"queued"`
	AlarmQueued        int          `json:"alarmQueued"`
	MaxQueue           int          `json:"maxQueue"`
	Written            int          `json:"written"`
	Dropped            int          `json:"dropped"`
	WriteRatePerMin    int          `json:"writeRatePerMin"`
	LastFlushAt        int64        `json:"lastFlushAt,omitempty"`
	LastFlushLatencyMs int64        `json:"lastFlushLatencyMs,omitempty"`
	Error              string       `json:"error,omitempty"`
}

// Driver 是时序库驱动插件接口。
type Driver interface {
	Kind() string
	Descriptor() DriverDescriptor
	Validate(params map[string]any) error
	Open(cfg SinkConfig, deps RuntimeDeps) (Backend, error)
}

// Backend 是已打开的数据源后端连接抽象。
type Backend interface {
	Endpoint() string
	DatabaseName() string
	TestConnection(ctx context.Context) TestReport
	InitSchema(ctx context.Context) error
	WritePoints(ctx context.Context, points []Point) error
	WriteAlarms(ctx context.Context, events []AlarmEvent) error
	WriteSnapshot(ctx context.Context, rec SnapshotRecord) error
	Close() error
}

// HistoryReader 可选接口：支持历史曲线降采样查询。
type HistoryReader interface {
	QueryHistory(ctx context.Context, tags []QueryTag, startMs, endMs int64, intervalSec int) (map[string][]HistoryPoint, error)
}

// SchemaInspector 可选接口：支持查看库表结构与保留策略。
type SchemaInspector interface {
	InspectSchema(ctx context.Context) (SchemaOverview, error)
}

// RetentionManager 可选接口：支持修改数据留存天数。
type RetentionManager interface {
	ApplyRetention(ctx context.Context, policy RetentionConfig) error
}

// Purger 可选接口：支持清空/重建时序数据库（用于出厂重置）。
type Purger interface {
	Purge(ctx context.Context) error
}

// ReadOnlyQuerier 可选接口：支持受控只读探查查询（Stage 3 实现）。
type ReadOnlyQuerier interface {
	QueryReadOnly(ctx context.Context, query string, maxRows int) (*QueryResult, error)
}
