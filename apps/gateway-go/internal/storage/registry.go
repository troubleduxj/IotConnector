package storage

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	registryMu      sync.RWMutex
	drivers         = map[string]Driver{}
	plannedCatalog  = map[string]DriverDescriptor{}
	envPlaceholder  = regexp.MustCompile(`\$\{ENV:([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// Register 注册一款可用的时序库驱动。
func Register(d Driver) {
	if d == nil || strings.TrimSpace(d.Kind()) == "" {
		return
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	drivers[strings.ToLower(d.Kind())] = d
	delete(plannedCatalog, strings.ToLower(d.Kind()))
}

// RegisterPlanned 声明规划中的驱动元数据（供前端告知 Stage 2 支持路线，不可创建）。
func RegisterPlanned(desc DriverDescriptor) {
	registryMu.Lock()
	defer registryMu.Unlock()
	key := strings.ToLower(desc.Kind)
	if _, exists := drivers[key]; exists {
		return
	}
	desc.Available = false
	plannedCatalog[key] = desc
}

// GetDriver 按驱动名获取已注册实现。
func GetDriver(kind string) (Driver, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	d, ok := drivers[strings.ToLower(strings.TrimSpace(kind))]
	return d, ok
}

// ListDescriptors 返回全部驱动元数据（可用驱动在前，规划驱动在后，按名称稳定排序）。
func ListDescriptors() []DriverDescriptor {
	registryMu.RLock()
	defer registryMu.RUnlock()
	available := make([]DriverDescriptor, 0, len(drivers))
	for _, d := range drivers {
		desc := d.Descriptor()
		desc.Available = true
		available = append(available, desc)
	}
	sort.Slice(available, func(i, j int) bool {
		return driverRank(available[i].Kind) < driverRank(available[j].Kind)
	})
	planned := make([]DriverDescriptor, 0, len(plannedCatalog))
	for _, desc := range plannedCatalog {
		desc.Available = false
		planned = append(planned, desc)
	}
	sort.Slice(planned, func(i, j int) bool {
		return driverRank(planned[i].Kind) < driverRank(planned[j].Kind)
	})
	return append(available, planned...)
}

func driverRank(kind string) int {
	switch kind {
	case "tdengine":
		return 1
	case "influxdb2":
		return 2
	case "iotdb":
		return 3
	case "timescaledb":
		return 4
	case "sqlite":
		return 5
	default:
		return 10
	}
}

// ResolveEnvValue 在运行时展开 ${ENV:VAR_NAME} 占位符；不修改原始配置，避免凭据回传到前端。
func ResolveEnvValue(raw string) string {
	if !strings.Contains(raw, "${ENV:") {
		return raw
	}
	return envPlaceholder.ReplaceAllStringFunc(raw, func(match string) string {
		sub := envPlaceholder.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if val, ok := os.LookupEnv(sub[1]); ok {
			return val
		}
		return ""
	})
}

// ParamString 读取并展开字符串参数。
func ParamString(params map[string]any, key, fallback string) string {
	if params == nil {
		return fallback
	}
	raw, ok := params[key]
	if !ok || raw == nil {
		return fallback
	}
	if s, ok := raw.(string); ok {
		resolved := strings.TrimSpace(ResolveEnvValue(s))
		if resolved != "" {
			return resolved
		}
	}
	return fallback
}

// ParamRawString 读取未展开环境变量的原始字符串参数（用于展示或脱敏检查）。
func ParamRawString(params map[string]any, key, fallback string) string {
	if params == nil {
		return fallback
	}
	if s, ok := params[key].(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

// ParamInt 读取整型参数。
func ParamInt(params map[string]any, key string, fallback int) int {
	if params == nil {
		return fallback
	}
	switch v := params[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

// SinkConfigsFromRaw 从 config.Raw["databases"] 解析数据源列表。
func SinkConfigsFromRaw(raw any) []SinkConfig {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil
	}
	var out []SinkConfig
	if err := json.Unmarshal(encoded, &out); err != nil {
		return nil
	}
	res := make([]SinkConfig, 0, len(out))
	for _, cfg := range out {
		cfg.ID = strings.TrimSpace(cfg.ID)
		cfg.Driver = strings.ToLower(strings.TrimSpace(cfg.Driver))
		if cfg.ID == "" || cfg.Driver == "" {
			continue
		}
		if cfg.Name == "" {
			cfg.Name = cfg.ID
		}
		if cfg.Params == nil {
			cfg.Params = map[string]any{}
		}
		if cfg.Routing.Mode == "" {
			cfg.Routing.Mode = "all"
		}
		if cfg.Source == "" {
			cfg.Source = "config"
		}
		res = append(res, cfg)
	}
	return res
}

