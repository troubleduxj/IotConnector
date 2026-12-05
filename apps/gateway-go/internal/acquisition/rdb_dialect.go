package acquisition

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"
	go_ora "github.com/sijms/go-ora/v2"
	_ "modernc.org/sqlite"
)

type rdbDialect struct {
	engine     string // mysql | postgres | mssql | sqlite | oracle
	driverName string
}

func getRDBDialect(engine string) (rdbDialect, error) {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql", "mariadb":
		return rdbDialect{engine: "mysql", driverName: "mysql"}, nil
	case "postgres", "postgresql", "pg":
		return rdbDialect{engine: "postgres", driverName: "pgx"}, nil
	case "mssql", "sqlserver":
		return rdbDialect{engine: "mssql", driverName: "sqlserver"}, nil
	case "oracle", "ora":
		return rdbDialect{engine: "oracle", driverName: "oracle"}, nil
	case "sqlite", "sqlite3":
		return rdbDialect{engine: "sqlite", driverName: "sqlite"}, nil
	default:
		return rdbDialect{}, fmt.Errorf("不支持的关系数据库引擎 %q（支持 mysql / mssql / postgres / oracle / sqlite）", engine)
	}
}

func (d rdbDialect) quoteIdent(ident string) (string, error) {
	raw := strings.TrimSpace(ident)
	if raw == "" {
		return "", fmt.Errorf("表名或列名不能为空")
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("非法标识符 %q（最多支持 schema.table 两段）", ident)
	}
	quoted := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if !rdbIdentSegment.MatchString(p) {
			return "", fmt.Errorf("非法 SQL 标识符 %q（仅允许字母、数字、下划线且不能以数字开头）", ident)
		}
		switch d.engine {
		case "mysql":
			quoted = append(quoted, "`"+p+"`")
		case "mssql":
			quoted = append(quoted, "["+p+"]")
		default:
			quoted = append(quoted, `"`+p+`"`)
		}
	}
	return strings.Join(quoted, "."), nil
}

func (d rdbDialect) placeholder(index1Based int) string {
	switch d.engine {
	case "postgres":
		return fmt.Sprintf("$%d", index1Based)
	case "mssql":
		return fmt.Sprintf("@p%d", index1Based)
	case "oracle":
		return fmt.Sprintf(":%d", index1Based)
	default:
		return "?"
	}
}

func (d rdbDialect) buildWriteDSN(ch Channel, cfg rdbConfig) (string, error) {
	if d.engine != "sqlite" {
		return d.buildDSN(ch, cfg)
	}
	timeoutSec := cfg.QueryTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	filePath := strings.TrimSpace(cfg.FilePath)
	if filePath == "" {
		filePath = strings.TrimSpace(cfg.Database)
	}
	if filePath == "" {
		filePath = strings.TrimSpace(ch.Host)
	}
	if filePath == "" {
		return "", fmt.Errorf("SQLite 反写模式须指定设备数据库文件路径（filePath）")
	}
	return "file:" + filepath.ToSlash(filePath) +
		fmt.Sprintf("?mode=rw&_pragma=busy_timeout(%d)", timeoutSec*1000), nil
}

func (d rdbDialect) buildDSN(ch Channel, cfg rdbConfig) (string, error) {
	timeoutSec := cfg.QueryTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 5
	}
	pass := ResolveRDBEnvValue(cfg.Password)

	switch d.engine {
	case "sqlite":
		filePath := strings.TrimSpace(cfg.FilePath)
		if filePath == "" {
			filePath = strings.TrimSpace(cfg.Database)
		}
		if filePath == "" {
			filePath = strings.TrimSpace(ch.Host)
		}
		if filePath == "" {
			return "", fmt.Errorf("SQLite 采集模式须指定设备数据库文件路径（filePath 或 database）")
		}
		// 强制只读打开 + busy_timeout，避免锁死对方设备的本地写入进程
		return "file:" + filepath.ToSlash(filePath) +
			fmt.Sprintf("?mode=ro&_pragma=busy_timeout(%d)&_pragma=query_only(ON)", timeoutSec*1000), nil

	case "mysql":
		host := strings.TrimSpace(ch.Host)
		if host == "" {
			return "", fmt.Errorf("MySQL 主机地址不能为空")
		}
		port := ch.Port
		if port <= 0 {
			port = 3306
		}
		if cfg.Database == "" {
			return "", fmt.Errorf("MySQL 数据库名不能为空")
		}
		addr := net.JoinHostPort(host, strconv.Itoa(port))
		userInfo := url.UserPassword(cfg.Username, pass).String()
		// go-sql-driver/mysql DSN: user:pass@tcp(host:port)/dbname?params
		// Note: url.UserPassword escapes special characters; for raw mysql DSN use literal user:pass
		_ = userInfo
		params := url.Values{}
		params.Set("parseTime", "true")
		params.Set("charset", "utf8mb4")
		params.Set("timeout", fmt.Sprintf("%ds", timeoutSec))
		params.Set("readTimeout", fmt.Sprintf("%ds", timeoutSec))
		params.Set("writeTimeout", fmt.Sprintf("%ds", timeoutSec))
		if cfg.SSLMode == "require" || cfg.SSLMode == "verify-full" || cfg.SSLMode == "true" {
			if cfg.TLSCAPath != "" || cfg.TLSServerName != "" {
				tlsName, err := registerMySQLCustomTLS(cfg.SSLMode, cfg.TLSCAPath, cfg.TLSServerName)
				if err != nil {
					return "", err
				}
				params.Set("tls", tlsName)
			} else {
				params.Set("tls", "true")
			}
		} else if cfg.SSLMode == "skip-verify" {
			params.Set("tls", "skip-verify")
		}
		return fmt.Sprintf("%s:%s@tcp(%s)/%s?%s", cfg.Username, pass, addr, cfg.Database, params.Encode()), nil

	case "postgres":
		host := strings.TrimSpace(ch.Host)
		if host == "" {
			return "", fmt.Errorf("PostgreSQL 主机地址不能为空")
		}
		port := ch.Port
		if port <= 0 {
			port = 5432
		}
		if cfg.Database == "" {
			return "", fmt.Errorf("PostgreSQL 数据库名不能为空")
		}
		sslMode := cfg.SSLMode
		if sslMode == "" {
			sslMode = "disable"
		} else if sslMode == "skip-verify" {
			sslMode = "require"
		} else if sslMode == "require" && cfg.TLSCAPath != "" {
			sslMode = "verify-ca"
		}
		if cfg.TLSCAPath != "" {
			// 启动前即验证 CA 文件存在且为有效 PEM
			if _, err := buildRDBTLSConfig(cfg.SSLMode, cfg.TLSCAPath, cfg.TLSServerName); err != nil {
				return "", err
			}
		}
		u := &url.URL{
			Scheme: "postgres",
			User:   url.UserPassword(cfg.Username, pass),
			Host:   net.JoinHostPort(host, strconv.Itoa(port)),
			Path:   "/" + cfg.Database,
		}
		q := u.Query()
		q.Set("sslmode", sslMode)
		if cfg.TLSCAPath != "" {
			q.Set("sslrootcert", cfg.TLSCAPath)
		}
		q.Set("connect_timeout", strconv.Itoa(timeoutSec))
		u.RawQuery = q.Encode()
		return u.String(), nil

	case "mssql":
		host := strings.TrimSpace(ch.Host)
		if host == "" {
			return "", fmt.Errorf("SQL Server 主机地址不能为空")
		}
		port := ch.Port
		if port <= 0 {
			port = 1433
		}
		if cfg.Database == "" {
			return "", fmt.Errorf("SQL Server 数据库名不能为空")
		}
		if cfg.TLSCAPath != "" && (cfg.SSLMode == "require" || cfg.SSLMode == "verify-full") {
			if _, err := buildRDBTLSConfig(cfg.SSLMode, cfg.TLSCAPath, cfg.TLSServerName); err != nil {
				return "", err
			}
		}
		u := &url.URL{
			Scheme: "sqlserver",
			User:   url.UserPassword(cfg.Username, pass),
			Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		}
		q := u.Query()
		q.Set("database", cfg.Database)
		q.Set("connection timeout", strconv.Itoa(timeoutSec))
		q.Set("dial timeout", strconv.Itoa(timeoutSec))
		if cfg.SSLMode == "disable" || cfg.SSLMode == "" {
			q.Set("encrypt", "disable")
		} else if cfg.SSLMode == "skip-verify" {
			q.Set("encrypt", "true")
			q.Set("TrustServerCertificate", "true")
		} else {
			q.Set("encrypt", "true")
			q.Set("TrustServerCertificate", "false")
			if cfg.TLSCAPath != "" {
				q.Set("certificate", cfg.TLSCAPath)
			}
			if cfg.TLSServerName != "" {
				q.Set("HostNameInCertificate", cfg.TLSServerName)
			}
		}
		u.RawQuery = q.Encode()
		return u.String(), nil

	case "oracle":
		host := strings.TrimSpace(ch.Host)
		if host == "" {
			return "", fmt.Errorf("Oracle 主机地址不能为空")
		}
		port := ch.Port
		if port <= 0 {
			port = 1521
		}
		service := strings.TrimSpace(cfg.Database)
		if service == "" {
			return "", fmt.Errorf("Oracle 服务名 / SID (database) 不能为空")
		}
		opts := map[string]string{
			"TIMEOUT": strconv.Itoa(timeoutSec),
		}
		switch cfg.SSLMode {
		case "skip-verify":
			opts["SSL"] = "true"
			opts["SSL Verify"] = "false"
		case "require", "verify-full":
			opts["SSL"] = "true"
			opts["SSL Verify"] = "true"
			if cfg.TLSCAPath != "" {
				opts["WALLET"] = cfg.TLSCAPath
			}
		}
		return go_ora.BuildUrl(host, port, service, cfg.Username, pass, opts), nil
	default:
		return "", fmt.Errorf("unsupported engine %q", d.engine)
	}
}

func (d rdbDialect) buildLatestRowSQL(table string, cols []string, orderCol, whereClause string) (string, error) {
	qTable, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	selCols := "*"
	if len(cols) > 0 {
		quotedCols := make([]string, 0, len(cols))
		for _, c := range cols {
			qc, err := d.quoteIdent(c)
			if err != nil {
				return "", err
			}
			quotedCols = append(quotedCols, qc)
		}
		selCols = strings.Join(quotedCols, ", ")
	}
	whereSQL := ""
	if whereClause != "" {
		whereSQL = " WHERE " + whereClause
	}
	orderSQL := ""
	if orderCol != "" {
		qo, err := d.quoteIdent(orderCol)
		if err != nil {
			return "", err
		}
		orderSQL = " ORDER BY " + qo + " DESC"
	}
	if d.engine == "mssql" {
		return fmt.Sprintf("SELECT TOP 1 %s FROM %s%s%s", selCols, qTable, whereSQL, orderSQL), nil
	}
	if d.engine == "oracle" {
		return fmt.Sprintf("SELECT * FROM (SELECT %s FROM %s%s%s) WHERE ROWNUM <= 1", selCols, qTable, whereSQL, orderSQL), nil
	}
	return fmt.Sprintf("SELECT %s FROM %s%s%s LIMIT 1", selCols, qTable, whereSQL, orderSQL), nil
}

func (d rdbDialect) buildMaxCursorSQL(table, cursorCol, whereClause string) (string, error) {
	qTable, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	qCur, err := d.quoteIdent(cursorCol)
	if err != nil {
		return "", err
	}
	whereSQL := ""
	if whereClause != "" {
		whereSQL = " WHERE " + whereClause
	}
	return fmt.Sprintf("SELECT MAX(%s) FROM %s%s", qCur, qTable, whereSQL), nil
}

func (d rdbDialect) buildIncrementalSQL(table string, cols []string, cursorCol string, hasCursor bool, batchSize int, whereClause string) (string, error) {
	qTable, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	qCur, err := d.quoteIdent(cursorCol)
	if err != nil {
		return "", err
	}
	selCols := "*"
	if len(cols) > 0 {
		quotedCols := make([]string, 0, len(cols))
		for _, c := range cols {
			qc, err := d.quoteIdent(c)
			if err != nil {
				return "", err
			}
			quotedCols = append(quotedCols, qc)
		}
		selCols = strings.Join(quotedCols, ", ")
	}
	var conds []string
	if whereClause != "" {
		conds = append(conds, "("+whereClause+")")
	}
	if hasCursor {
		conds = append(conds, fmt.Sprintf("%s > %s", qCur, d.placeholder(1)))
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = " WHERE " + strings.Join(conds, " AND ")
	}
	if d.engine == "mssql" {
		return fmt.Sprintf("SELECT TOP %d %s FROM %s%s ORDER BY %s ASC", batchSize, selCols, qTable, whereSQL, qCur), nil
	}
	if d.engine == "oracle" {
		return fmt.Sprintf("SELECT * FROM (SELECT %s FROM %s%s ORDER BY %s ASC) WHERE ROWNUM <= %d", selCols, qTable, whereSQL, qCur, batchSize), nil
	}
	return fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s ASC LIMIT %d", selCols, qTable, whereSQL, qCur, batchSize), nil
}

func (d rdbDialect) buildKeyValueSQL(table, keyCol, valCol, tsCol string, keyCount int, whereClause string) (string, error) {
	qTable, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	qKey, err := d.quoteIdent(keyCol)
	if err != nil {
		return "", err
	}
	qVal, err := d.quoteIdent(valCol)
	if err != nil {
		return "", err
	}
	sel := qKey + ", " + qVal
	if tsCol != "" {
		qTS, err := d.quoteIdent(tsCol)
		if err != nil {
			return "", err
		}
		sel += ", " + qTS
	}
	placeholders := make([]string, 0, keyCount)
	for i := 1; i <= keyCount; i++ {
		placeholders = append(placeholders, d.placeholder(i))
	}
	var conds []string
	if whereClause != "" {
		conds = append(conds, "("+whereClause+")")
	}
	conds = append(conds, fmt.Sprintf("%s IN (%s)", qKey, strings.Join(placeholders, ", ")))
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s", sel, qTable, strings.Join(conds, " AND ")), nil
}

func (d rdbDialect) listTablesSQL(database string) (string, []any) {
	switch d.engine {
	case "mysql":
		return `SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = ? ORDER BY table_name LIMIT 200`, []any{database}
	case "postgres":
		return `SELECT CASE WHEN table_schema = 'public' THEN table_name ELSE table_schema || '.' || table_name END AS name, table_type FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog', 'information_schema') ORDER BY name LIMIT 200`, nil
	case "mssql":
		return `SELECT TOP 200 CASE WHEN TABLE_SCHEMA = 'dbo' THEN TABLE_NAME ELSE TABLE_SCHEMA + '.' + TABLE_NAME END AS name, TABLE_TYPE FROM INFORMATION_SCHEMA.TABLES ORDER BY name`, nil
	case "oracle":
		return `SELECT * FROM (SELECT table_name AS name, 'TABLE' AS table_type FROM user_tables UNION ALL SELECT view_name AS name, 'VIEW' AS table_type FROM user_views ORDER BY 1) WHERE ROWNUM <= 200`, nil
	default: // sqlite
		return `SELECT name, type FROM sqlite_master WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%' ORDER BY name LIMIT 200`, nil
	}
}

func (d rdbDialect) previewTableSQL(table string, limit int) (string, error) {
	qTable, err := d.quoteIdent(table)
	if err != nil {
		return "", err
	}
	if d.engine == "mssql" {
		return fmt.Sprintf("SELECT TOP %d * FROM %s", limit, qTable), nil
	}
	if d.engine == "oracle" {
		return fmt.Sprintf("SELECT * FROM %s WHERE ROWNUM <= %d", qTable, limit), nil
	}
	return fmt.Sprintf("SELECT * FROM %s LIMIT %d", qTable, limit), nil
}
