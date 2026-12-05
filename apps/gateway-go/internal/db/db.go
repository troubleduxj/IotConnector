// Package db 管理网关的 SQLite 状态库（G1）。
//
// 选用 modernc.org/sqlite：纯 Go 实现，CGO_ENABLED=0 即可交叉编译 Windows/Linux，
// 保持单可执行文件交付。时序历史仍写 TDengine，这里只存状态类数据（用户、会话等）。
package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const FileName = "gateway.db"

// DB 包装 *sql.DB。SQLite 同一时刻只允许一个写者，写连接数限制为 1，
// 同时提供独立只读连接池 RO()（mode=ro, MaxOpenConns=4），在 WAL 模式下实现读写并行，
// 避免并发写入返回 SQLITE_BUSY 或长查询阻塞写入。
type DB struct {
	*sql.DB
	ro   *sql.DB
	Path string
}

// RO 返回用于只读查询的连接池；内存库或未开启只读池时回退至主连接。
func (db *DB) RO() *sql.DB {
	if db == nil {
		return nil
	}
	if db.ro != nil {
		return db.ro
	}
	return db.DB
}

// Close 同时关闭只读连接池与主写连接。
func (db *DB) Close() error {
	if db == nil {
		return nil
	}
	var roErr error
	if db.ro != nil {
		roErr = db.ro.Close()
	}
	rwErr := db.DB.Close()
	if rwErr != nil {
		return rwErr
	}
	return roErr
}

// Open 打开（必要时创建）dataDir 下的 gateway.db 并执行全部迁移。
func Open(ctx context.Context, dataDir string) (*DB, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	path := filepath.Join(dataDir, FileName)
	return OpenPath(ctx, path)
}

// OpenPath 打开指定路径的数据库文件；测试可传 t.TempDir() 下的路径。
func OpenPath(ctx context.Context, path string) (*DB, error) {
	// _pragma 在每个新连接上执行，保证所有连接设置一致。
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=synchronous(NORMAL)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetConnMaxIdleTime(0)
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", path, err)
	}
	db := &DB{DB: sqlDB, Path: path}
	if err := db.migrate(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o640)
	// 打开独立只读池（WAL 下允许与单写者并行读取，MaxOpenConns=4）。
	roDSN := "file:" + filepath.ToSlash(path) +
		"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)"
	if roDB, roErr := sql.Open("sqlite", roDSN); roErr == nil {
		roDB.SetMaxOpenConns(4)
		roDB.SetMaxIdleConns(2)
		if roDB.PingContext(pingCtx) == nil {
			db.ro = roDB
		} else {
			_ = roDB.Close()
		}
	}
	return db, nil
}

// migration 是一次 schema 变更。只能追加，不能修改已发布的条目。
type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{1, "users and sessions", `
CREATE TABLE users (
    id                   TEXT PRIMARY KEY,
    username             TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash        TEXT NOT NULL,
    role                 TEXT NOT NULL CHECK (role IN ('viewer','operator','engineer','admin')),
    must_change_password INTEGER NOT NULL DEFAULT 0,
    disabled             INTEGER NOT NULL DEFAULT 0,
    -- 每次改密、改角色、禁用时递增；会话记录签发时的版本，不一致即失效
    token_version        INTEGER NOT NULL DEFAULT 1,
    failed_attempts      INTEGER NOT NULL DEFAULT 0,
    locked_until         INTEGER NOT NULL DEFAULT 0,
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL
);
CREATE TABLE sessions (
    token_hash    TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_version INTEGER NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    client_ip     TEXT NOT NULL DEFAULT '',
    user_agent    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user ON sessions(user_id);
CREATE INDEX sessions_expires ON sessions(expires_at);
`},
	// 阶段 3（G2–G4）：原先以 JSON/JSONL 文件持久化的状态。id 由各存储显式分配。
	{2, "state stores", `
CREATE TABLE outbox_points (
    id        INTEGER PRIMARY KEY,
    tag_id    TEXT NOT NULL,
    tag_name  TEXT NOT NULL,
    channel   TEXT NOT NULL,
    data_type TEXT NOT NULL,
    value     REAL NOT NULL,
    ts        INTEGER NOT NULL
);
CREATE TABLE outbox_alarms (
    id      INTEGER PRIMARY KEY,
    payload TEXT NOT NULL
);
CREATE TABLE history_points (
    tag_id TEXT NOT NULL,
    ts     INTEGER NOT NULL,
    value  REAL NOT NULL
);
CREATE INDEX history_tag_ts ON history_points(tag_id, ts);
CREATE TABLE alarm_events (
    id      TEXT PRIMARY KEY,
    ts      INTEGER NOT NULL,
    payload TEXT NOT NULL
);
CREATE INDEX alarm_events_ts ON alarm_events(ts);
CREATE TABLE audit_events (
    id     INTEGER PRIMARY KEY,
    at     INTEGER NOT NULL,
    actor  TEXT NOT NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    detail TEXT NOT NULL
);
CREATE INDEX audit_events_at ON audit_events(at);
CREATE TABLE shadow_entries (
    tag_id   TEXT PRIMARY KEY,
    reported TEXT,
    desired  TEXT
);
CREATE TABLE northbound_queue (
    id      INTEGER PRIMARY KEY,
    topic   TEXT NOT NULL,
    payload BLOB NOT NULL,
    retain  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE kv (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`},
	// G6：采集配置整份存库，每次保存一个版本；config.json 只是镜像。
	{3, "config versions", `
CREATE TABLE config_versions (
    version    INTEGER PRIMARY KEY AUTOINCREMENT,
    saved_at   INTEGER NOT NULL,
    actor      TEXT NOT NULL DEFAULT '',
    sha256     TEXT NOT NULL,
    body       TEXT NOT NULL
);
`},
	// Phase 1：outbox 支持质量码与字符串值，配方下发历史独立建表。
	{4, "outbox quality/str_val and recipe downloads", `
ALTER TABLE outbox_points ADD COLUMN quality INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox_points ADD COLUMN str_val TEXT NOT NULL DEFAULT '';
CREATE TABLE recipe_downloads (
    id          TEXT PRIMARY KEY,
    recipe_id   TEXT NOT NULL,
    recipe_name TEXT NOT NULL,
    actor       TEXT NOT NULL DEFAULT '',
    ok          INTEGER NOT NULL DEFAULT 0,
    ts          INTEGER NOT NULL,
    results     TEXT NOT NULL
);
CREATE INDEX recipe_downloads_ts ON recipe_downloads(ts);
`},
	// Multi-TSDB Stage 1：outbox 按 sink_id 隔离多数据源队列；本地 SQLite 支持存储规则快照归档。
	{5, "multi-sink outbox and local snapshots", `
ALTER TABLE outbox_points ADD COLUMN sink_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE outbox_alarms ADD COLUMN sink_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX outbox_points_sink_id ON outbox_points(sink_id, id);
CREATE INDEX outbox_alarms_sink_id ON outbox_alarms(sink_id, id);
CREATE TABLE storage_snapshots (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    table_name TEXT NOT NULL,
    batch_id   TEXT NOT NULL DEFAULT '',
    ts         INTEGER NOT NULL,
    fields     TEXT NOT NULL
);
CREATE INDEX storage_snapshots_tbl_ts ON storage_snapshots(table_name, ts);
`},
}

func (db *DB) migrate(ctx context.Context) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
        version    INTEGER PRIMARY KEY,
        name       TEXT NOT NULL,
        applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	current, err := db.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	latest := migrations[len(migrations)-1].version
	if current > latest {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d); upgrade the gateway", current, latest)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)`,
			m.version, m.name, time.Now().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}

// SchemaVersion 返回已应用的最高迁移版本，空库为 0。
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	var version sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return int(version.Int64), nil
}
