package storage

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultQueryMaxRows = 200
	HardQueryMaxRows    = 200
	DefaultQueryTimeout = 10 * time.Second
	MaxQueryLength      = 4096
)

var (
	tdengineForbidden = wordListRegex(
		"DROP", "DELETE", "INSERT", "UPDATE", "ALTER", "CREATE", "TRUNCATE",
		"GRANT", "REVOKE", "KILL", "IMPORT", "OUTFILE", "RESET", "COMPACT", "FLUSH",
	)
	iotdbForbidden = wordListRegex(
		"DROP", "DELETE", "INSERT", "UPDATE", "ALTER", "CREATE", "SET", "UNSET",
		"LOAD", "FLUSH", "MERGE", "GRANT", "REVOKE", "KILL", "CLEAR", "REMOVE", "STOP", "START",
	)
	sqliteForbidden = wordListRegex(
		"DROP", "DELETE", "INSERT", "UPDATE", "ALTER", "CREATE", "REPLACE",
		"PRAGMA", "ATTACH", "DETACH", "VACUUM", "REINDEX", "TRIGGER",
	)
	sqliteSensitiveTables = wordListRegex(
		"USERS", "SESSIONS", "AUDIT_EVENTS", "KV",
		"SQLITE_MASTER", "SQLITE_SCHEMA", "SQLITE_TEMP_MASTER", "SQLITE_TEMP_SCHEMA",
	)
	fluxForbidden = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])(to\s*\(|experimental\.to\s*\(|sql\.to\s*\(|http\.|socket\.from\s*\(|secrets\.|slack\.|pagerduty\.|opsgenie\.|teams\.|telegram\.|discord\.|pushbullet\.|victorops\.|tasks\.)`)
	fluxAllowed   = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])(from\s*\(|buckets\s*\(|schema\.[A-Za-z_]+)`)
)

func wordListRegex(words ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(` + strings.Join(words, "|") + `)\b`)
}

// ClampQueryMaxRows 将单次探查返回上限钳制在 [1, HardQueryMaxRows]。
func ClampQueryMaxRows(n int) int {
	if n <= 0 || n > HardQueryMaxRows {
		return DefaultQueryMaxRows
	}
	return n
}

// ValidateReadOnlyQuery 对只读探查语句执行四层安全校验：
// 1. 长度与空值检查；2. 剥离注释（防 /* SELECT */ DROP 绕过）并掩码字符串字面量；
// 3. 禁止 SQL 分号多语句拼接；4. 按引擎方言白名单前缀 + 禁写/敏感表黑名单校验。
func ValidateReadOnlyQuery(driverKind, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("查询语句不能为空")
	}
	if len(trimmed) > MaxQueryLength {
		return "", fmt.Errorf("查询语句超过长度上限（%d 字符）", MaxQueryLength)
	}

	kind := strings.ToLower(strings.TrimSpace(driverKind))
	isFlux := kind == "influxdb2"

	cleaned, masked := stripCommentsAndMaskStrings(trimmed, isFlux)
	cleaned = strings.TrimSpace(cleaned)
	masked = strings.TrimSpace(masked)
	if cleaned == "" || masked == "" {
		return "", fmt.Errorf("剥离注释后查询语句为空")
	}

	if isFlux {
		if fluxForbidden.MatchString(masked) {
			return "", fmt.Errorf("只读安全策略已拦截：Flux 语句包含写入或外发函数")
		}
		if !fluxAllowed.MatchString(masked) {
			return "", fmt.Errorf("只读安全策略已拦截：Flux 查询必须包含 from(...)、buckets() 或 schema.* 只读数据源")
		}
		return cleaned, nil
	}

	// SQL 方言：允许末尾单个分号，严格禁止中间分号（防多语句注入）
	cleaned = strings.TrimRight(cleaned, " \t\r\n")
	masked = strings.TrimRight(masked, " \t\r\n")
	if strings.HasSuffix(masked, ";") {
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, ";"))
		masked = strings.TrimSpace(strings.TrimSuffix(masked, ";"))
	}
	if strings.Contains(masked, ";") {
		return "", fmt.Errorf("只读安全策略已拦截：禁止使用分号拼接多条 SQL 语句")
	}

	fields := strings.Fields(masked)
	if len(fields) == 0 {
		return "", fmt.Errorf("查询语句无效")
	}
	firstWord := strings.ToUpper(fields[0])

	switch kind {
	case "tdengine":
		if firstWord != "SELECT" && firstWord != "SHOW" && firstWord != "DESCRIBE" && firstWord != "DESC" {
			return "", fmt.Errorf("TDengine 只读探查仅允许 SELECT / SHOW / DESCRIBE 语句（禁止 %s）", firstWord)
		}
		if m := tdengineForbidden.FindString(masked); m != "" {
			return "", fmt.Errorf("只读安全策略已拦截危险关键字：%s", strings.ToUpper(m))
		}
	case "iotdb":
		if firstWord != "SELECT" && firstWord != "SHOW" && firstWord != "COUNT" {
			return "", fmt.Errorf("Apache IoTDB 只读探查仅允许 SELECT / SHOW / COUNT 语句（禁止 %s）", firstWord)
		}
		if m := iotdbForbidden.FindString(masked); m != "" {
			return "", fmt.Errorf("只读安全策略已拦截危险关键字：%s", strings.ToUpper(m))
		}
	case "sqlite":
		if firstWord != "SELECT" {
			return "", fmt.Errorf("内置 SQLite 只读探查仅允许 SELECT 语句（禁止 %s）", firstWord)
		}
		if m := sqliteForbidden.FindString(masked); m != "" {
			return "", fmt.Errorf("只读安全策略已拦截危险关键字：%s", strings.ToUpper(m))
		}
		if m := sqliteSensitiveTables.FindString(masked); m != "" {
			return "", fmt.Errorf("安全策略已拦截：禁止在只读探查中访问敏感系统表 %s", strings.ToLower(m))
		}
	default:
		return "", fmt.Errorf("驱动 %q 不支持只读查询探查", driverKind)
	}

	return cleaned, nil
}

// stripCommentsAndMaskStrings 移除注释得到可执行语句 cleaned，并将字符串字面量替换为 '' 得到用于关键字扫描的 masked。
func stripCommentsAndMaskStrings(src string, fluxComments bool) (cleaned string, masked string) {
	var c, m strings.Builder
	c.Grow(len(src))
	m.Grow(len(src))

	n := len(src)
	i := 0
	for i < n {
		ch := src[i]
		// 单引号或双引号字符串字面量：原样保留到 cleaned，在 masked 中仅输出空引号占位
		if ch == '\'' || ch == '"' {
			quote := ch
			c.WriteByte(quote)
			m.WriteByte(quote)
			i++
			for i < n {
				cur := src[i]
				c.WriteByte(cur)
				if cur == '\\' && i+1 < n {
					i++
					c.WriteByte(src[i])
					i++
					continue
				}
				if cur == quote {
					// SQL 连续两个引号转义 ''
					if !fluxComments && i+1 < n && src[i+1] == quote {
						c.WriteByte(src[i+1])
						i += 2
						continue
					}
					m.WriteByte(quote)
					i++
					break
				}
				i++
			}
			continue
		}
		// 块注释 /* ... */
		if !fluxComments && ch == '/' && i+1 < n && src[i+1] == '*' {
			c.WriteByte(' ')
			m.WriteByte(' ')
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		// 行注释：SQL 用 --，Flux 用 //
		if (!fluxComments && ch == '-' && i+1 < n && src[i+1] == '-') ||
			(fluxComments && ch == '/' && i+1 < n && src[i+1] == '/') {
			c.WriteByte(' ')
			m.WriteByte(' ')
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		c.WriteByte(ch)
		m.WriteByte(ch)
		i++
	}
	return c.String(), m.String()
}
