package acquisition

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

const maxRDBQueryLength = 4096

var (
	rdbEnvPlaceholder    = regexp.MustCompile(`\$\{ENV:([A-Za-z_][A-Za-z0-9_]*)\}`)
	rdbIdentSegment      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	rdbForbiddenSQL      = regexp.MustCompile(`(?i)\b(DROP|DELETE|INSERT|UPDATE|ALTER|CREATE|TRUNCATE|REPLACE|MERGE|GRANT|REVOKE|EXEC|EXECUTE|CALL|PRAGMA|ATTACH|DETACH|VACUUM|REINDEX|OUTFILE|DUMPFILE|SHUTDOWN|KILL|XP_[A-Za-z0-9_]*|SP_[A-Za-z0-9_]*)\b`)
	rdbForbiddenWriteSQL = regexp.MustCompile(`(?i)\b(DROP|DELETE|ALTER|CREATE|TRUNCATE|REPLACE|MERGE|GRANT|REVOKE|EXEC|EXECUTE|CALL|PRAGMA|ATTACH|DETACH|VACUUM|REINDEX|OUTFILE|DUMPFILE|SHUTDOWN|KILL|XP_[A-Za-z0-9_]*|SP_[A-Za-z0-9_]*)\b`)
	rdbIntoClause        = regexp.MustCompile(`(?i)\bINTO\s+(OUTFILE|DUMPFILE|[A-Za-z_#\[])`)
	rdbInsertPrefix      = regexp.MustCompile(`(?is)^INSERT\s+INTO\s+\S+`)
	rdbUpdateWhere       = regexp.MustCompile(`(?is)^UPDATE\s+.+\s+SET\s+.+\s+WHERE\s+\S+`)
	rdbWritePlaceholder  = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
)

// ResolveRDBEnvValue 在连接时展开 ${ENV:VAR_NAME} 占位符，不回写配置。
func ResolveRDBEnvValue(raw string) string {
	if !strings.Contains(raw, "${ENV:") {
		return raw
	}
	return rdbEnvPlaceholder.ReplaceAllStringFunc(raw, func(match string) string {
		sub := rdbEnvPlaceholder.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if val, ok := os.LookupEnv(sub[1]); ok {
			return val
		}
		return ""
	})
}

// ValidateRDBReadOnlySQL 对关系库自定义采集 SQL 做严格只读校验（剥离注释、掩码字面量、禁多语句、仅允许 SELECT/WITH）。
func ValidateRDBReadOnlySQL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("自定义 SQL 不能为空")
	}
	if len(trimmed) > maxRDBQueryLength {
		return "", fmt.Errorf("自定义 SQL 超过最大长度（%d 字符）", maxRDBQueryLength)
	}
	cleaned, masked := stripRDBCommentsAndMask(trimmed)
	cleaned = strings.TrimRight(strings.TrimSpace(cleaned), " \t\r\n")
	masked = strings.TrimRight(strings.TrimSpace(masked), " \t\r\n")
	if cleaned == "" || masked == "" {
		return "", fmt.Errorf("剥离注释后 SQL 为空")
	}
	if strings.HasSuffix(masked, ";") {
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, ";"))
		masked = strings.TrimSpace(strings.TrimSuffix(masked, ";"))
	}
	if strings.Contains(masked, ";") {
		return "", fmt.Errorf("只读安全守卫已拦截：禁止分号拼接多条 SQL 语句")
	}
	fields := strings.Fields(masked)
	if len(fields) == 0 {
		return "", fmt.Errorf("SQL 语句无效")
	}
	first := strings.ToUpper(fields[0])
	if first != "SELECT" && first != "WITH" {
		return "", fmt.Errorf("关系库采集仅允许 SELECT / WITH 只读查询（禁止 %s）", first)
	}
	if m := rdbForbiddenSQL.FindString(masked); m != "" {
		return "", fmt.Errorf("只读安全守卫已拦截危险关键字：%s", strings.ToUpper(m))
	}
	if rdbIntoClause.MatchString(masked) {
		return "", fmt.Errorf("只读安全守卫已拦截：禁止 SELECT INTO / OUTFILE 语句")
	}
	return cleaned, nil
}

// ValidateRDBWhereClause 校验可视化模式下的可选 WHERE 条件片段。
func ValidateRDBWhereClause(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 512 {
		return "", fmt.Errorf("WHERE 过滤条件过长（上限 512 字符）")
	}
	cleaned, masked := stripRDBCommentsAndMask(trimmed)
	cleaned = strings.TrimSpace(cleaned)
	masked = strings.TrimSpace(masked)
	if strings.Contains(masked, ";") {
		return "", fmt.Errorf("WHERE 条件禁止包含分号")
	}
	if m := rdbForbiddenSQL.FindString(masked); m != "" {
		return "", fmt.Errorf("WHERE 条件包含禁止关键字：%s", strings.ToUpper(m))
	}
	return cleaned, nil
}

// ValidateRDBWriteTemplate 校验管理员授权的受控参数化反写模板：
// 1. 仅允许单条 INSERT INTO ... 或带 WHERE 的 UPDATE ... SET ... WHERE ...；
// 2. 硬拦截无 WHERE 全表更新、DELETE/DDL/EXEC/OUTFILE 及分号多语句拼接；
// 3. 必须包含 {{value}} 占位符，且所有 {{...}} 仅限白名单（value / tag / address / ts）。
func ValidateRDBWriteTemplate(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("已启用受控反写但未配置反写 SQL 模板 (writeSqlTemplate)")
	}
	if len(trimmed) > maxRDBQueryLength {
		return "", fmt.Errorf("反写 SQL 模板超过最大长度（%d 字符）", maxRDBQueryLength)
	}
	cleaned, masked := stripRDBCommentsAndMask(trimmed)
	cleaned = strings.TrimRight(strings.TrimSpace(cleaned), " \t\r\n")
	masked = strings.TrimRight(strings.TrimSpace(masked), " \t\r\n")
	if cleaned == "" || masked == "" {
		return "", fmt.Errorf("剥离注释后反写 SQL 模板为空")
	}
	if strings.HasSuffix(masked, ";") {
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, ";"))
		masked = strings.TrimSpace(strings.TrimSuffix(masked, ";"))
	}
	if strings.Contains(masked, ";") {
		return "", fmt.Errorf("受控反写安全守卫已拦截：禁止分号拼接多条 SQL 语句")
	}
	fields := strings.Fields(masked)
	if len(fields) == 0 {
		return "", fmt.Errorf("反写 SQL 模板无效")
	}
	first := strings.ToUpper(fields[0])
	switch first {
	case "INSERT":
		if !rdbInsertPrefix.MatchString(masked) {
			return "", fmt.Errorf("反写 INSERT 模板须以 INSERT INTO <table> 开头")
		}
	case "UPDATE":
		if !rdbUpdateWhere.MatchString(masked) {
			return "", fmt.Errorf("受控反写安全守卫已拦截：UPDATE 模板必须包含 SET 与 WHERE 条件，禁止全表更新")
		}
	default:
		return "", fmt.Errorf("受控反写仅允许单条 INSERT INTO 或带 WHERE 的 UPDATE（禁止 %s）", first)
	}
	if m := rdbForbiddenWriteSQL.FindString(masked); m != "" {
		return "", fmt.Errorf("受控反写安全守卫已拦截危险关键字：%s", strings.ToUpper(m))
	}
	matches := rdbWritePlaceholder.FindAllStringSubmatch(cleaned, -1)
	hasValue := false
	for _, m := range matches {
		key := strings.ToLower(m[1])
		switch key {
		case "value":
			hasValue = true
		case "tag", "address", "ts":
		default:
			return "", fmt.Errorf("反写 SQL 模板包含未授权占位符 {{%s}}（仅支持 {{value}} / {{tag}} / {{address}} / {{ts}}）", m[1])
		}
	}
	if !hasValue {
		return "", fmt.Errorf("反写 SQL 模板必须包含 {{value}} 参数占位符")
	}
	return cleaned, nil
}

// CompileRDBWriteTemplate 将校验通过的反写模板编译为方言参数化 SQL 与绑定参数切片（零字符串拼接注入）。
func CompileRDBWriteTemplate(raw string, dialect rdbDialect, tag Tag, val Value, now time.Time) (string, []any, error) {
	cleaned, err := ValidateRDBWriteTemplate(raw)
	if err != nil {
		return "", nil, err
	}
	rawVal, ok := extractRawRDBWriteValue(val)
	if !ok {
		return "", nil, fmt.Errorf("写入值不能为空")
	}
	addrKey := extractRDBWriteAddress(tag.Address)
	tsStr := now.UTC().Format(time.RFC3339)

	var (
		args  []any
		index = 1
	)
	compiled := rdbWritePlaceholder.ReplaceAllStringFunc(cleaned, func(match string) string {
		sub := rdbWritePlaceholder.FindStringSubmatch(match)
		key := strings.ToLower(sub[1])
		ph := dialect.placeholder(index)
		index++
		switch key {
		case "value":
			args = append(args, rawVal)
		case "tag":
			args = append(args, tag.Name)
		case "address":
			args = append(args, addrKey)
		case "ts":
			args = append(args, tsStr)
		}
		return ph
	})
	return compiled, args, nil
}

func extractRawRDBWriteValue(v Value) (any, bool) {
	if v.Number != nil {
		return *v.Number, true
	}
	if v.Bool != nil {
		return *v.Bool, true
	}
	if v.String != nil {
		return *v.String, true
	}
	return nil, false
}

func extractRDBWriteAddress(addr string) string {
	trimmed := strings.TrimSpace(addr)
	for _, prefix := range []string{"col:", "sql:", "kv:", "COL:", "SQL:", "KV:"} {
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	return trimmed
}

func stripRDBCommentsAndMask(src string) (cleaned string, masked string) {
	var c, m strings.Builder
	c.Grow(len(src))
	m.Grow(len(src))
	n := len(src)
	i := 0
	for i < n {
		ch := src[i]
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
					if i+1 < n && src[i+1] == quote {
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
		if ch == '/' && i+1 < n && src[i+1] == '*' {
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
		if ch == '-' && i+1 < n && src[i+1] == '-' {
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
