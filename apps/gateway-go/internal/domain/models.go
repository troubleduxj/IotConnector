package domain

// Channel is the strongly-typed model for an acquisition channel.
type Channel struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Protocol       string         `json:"protocol"`
	Host           string         `json:"host"`
	Port           int            `json:"port"`
	Enabled        bool           `json:"enabled"`
	PollIntervalMs int            `json:"pollIntervalMs"`
	Params         map[string]any `json:"params"`
}

// Tag is the strongly-typed model for a monitored/writable tag.
type Tag struct {
	ID          string   `json:"id"`
	ChannelID   string   `json:"channelId"`
	Name        string   `json:"name"`
	Address     string   `json:"address"`
	DataType    string   `json:"dataType"`
	Unit        string   `json:"unit"`
	Description string   `json:"description,omitempty"`
	Scale       float64  `json:"scale"`
	Offset      float64  `json:"offset"`
	EngMin      *float64 `json:"engMin,omitempty"`
	EngMax      *float64 `json:"engMax,omitempty"`
}

// AlarmRule represents a threshold or rate-of-change alarm definition.
type AlarmRule struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	TagID          string   `json:"tagId"`
	Kind           string   `json:"kind"`
	Threshold      float64  `json:"threshold"`
	High           *float64 `json:"high,omitempty"`
	Low            *float64 `json:"low,omitempty"`
	Deadband       float64  `json:"deadband,omitempty"`
	DelaySec       int      `json:"delaySec,omitempty"`
	MinIntervalSec int      `json:"minIntervalSec,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Enabled        bool     `json:"enabled"`
	Message        string   `json:"message,omitempty"`
}

// RecipeItem binds a tag ID to a target value within a Recipe.
type RecipeItem struct {
	TagID string `json:"tagId"`
	Value any    `json:"value"`
}

// Recipe represents a batch parameter download preset.
type Recipe struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Items       []RecipeItem `json:"items"`
}

// ScriptTrigger defines when an edge script runs.
type ScriptTrigger struct {
	Type       string `json:"type"`
	IntervalMs int    `json:"intervalMs,omitempty"`
	TagID      string `json:"tagId,omitempty"`
}

// ScriptConfig represents a persisted edge JavaScript automation script.
type ScriptConfig struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Code        string        `json:"code"`
	Trigger     ScriptTrigger `json:"trigger"`
	Enabled     bool          `json:"enabled"`
}

// StorageTask configures periodic, change, edge, or condition-triggered persistence.
type StorageTask struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Trigger      string   `json:"trigger"`
	IntervalMs   int      `json:"intervalMs,omitempty"`
	TriggerTagID string   `json:"triggerTagId,omitempty"`
	Condition    string   `json:"condition,omitempty"`
	Deadband     float64  `json:"deadband,omitempty"`
	Table        string   `json:"table,omitempty"`
	TagIDs       []string `json:"tagIds"`
}

// NotificationConfig holds alarm notification channel settings.
type NotificationConfig struct {
	Enabled       bool           `json:"enabled"`
	NotifyOnClear bool           `json:"notifyOnClear,omitempty"`
	Webhook       map[string]any `json:"webhook,omitempty"`
	DingTalk      map[string]any `json:"dingtalk,omitempty"`
	WeCom         map[string]any `json:"wecom,omitempty"`
	Email         map[string]any `json:"email,omitempty"`
}

// NorthboundConfig holds MQTT / Sparkplug B northbound publishing parameters.
type NorthboundConfig struct {
	Enabled        bool   `json:"enabled"`
	URL            string `json:"url"`
	Username       string `json:"username,omitempty"`
	Password       string `json:"password,omitempty"`
	GroupID        string `json:"groupId"`
	NodeID         string `json:"nodeId"`
	DataFlushMs    int    `json:"dataFlushMs,omitempty"`
	LegacyCmdTopic bool   `json:"legacyCmdTopic,omitempty"`
}
