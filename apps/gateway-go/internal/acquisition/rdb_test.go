package acquisition

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memCursorStore struct {
	mu   sync.Mutex
	data map[string]string
}

func (m *memCursorStore) GetCursor(_ context.Context, id string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[id]
	return v, ok
}
func (m *memCursorStore) SetCursor(_ context.Context, id, val string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.data[id] = val
	return nil
}
func (m *memCursorStore) DeleteCursor(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, id)
	return nil
}

func createMockDeviceSQLite(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "device_aoi.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	schema := `
CREATE TABLE device_status (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    update_time INTEGER NOT NULL,
    temp REAL NOT NULL,
    running INTEGER NOT NULL,
    extra_json TEXT NOT NULL
);
CREATE TABLE inspect_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at INTEGER NOT NULL,
    sn TEXT NOT NULL,
    voltage REAL NOT NULL,
    pass_flag INTEGER NOT NULL
);
CREATE TABLE realtime_tags (
    tag_name TEXT PRIMARY KEY,
    tag_value TEXT NOT NULL,
    update_time INTEGER NOT NULL
);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return dbPath, db
}

func TestRDBReadOnlyGuardAndDialects(t *testing.T) {
	okSQL := []string{
		"SELECT temp, pressure FROM device_status ORDER BY id DESC LIMIT 1;",
		"WITH latest AS (SELECT * FROM a) SELECT temp FROM latest WHERE note = 'DELETE; DROP'",
	}
	for _, q := range okSQL {
		if _, err := ValidateRDBReadOnlySQL(q); err != nil {
			t.Errorf("expected allowed SQL %q, got err=%v", q, err)
		}
	}
	badSQL := []string{
		"",
		"DELETE FROM device_status",
		"/* SELECT 1 */ DROP TABLE device_status",
		"SELECT 1; UPDATE device_status SET temp = 0",
		"EXEC sp_who",
		"SELECT * INTO evil_copy FROM device_status",
		"PRAGMA user_version = 1",
	}
	for _, q := range badSQL {
		if _, err := ValidateRDBReadOnlySQL(q); err == nil {
			t.Errorf("expected blocked SQL %q, but allowed", q)
		}
	}

	// Dialect SQL & quoting checks across MySQL, PostgreSQL, MSSQL, SQLite
	for _, tc := range []struct {
		engine    string
		wantTop   string
		wantQuote string
		wantParam string
	}{
		{"mysql", "LIMIT 1", "`device_status`", "?"},
		{"postgres", "LIMIT 1", `"device_status"`, "$1"},
		{"mssql", "TOP 1", "[device_status]", "@p1"},
		{"sqlite", "LIMIT 1", `"device_status"`, "?"},
	} {
		d, err := getRDBDialect(tc.engine)
		if err != nil {
			t.Fatalf("dialect %s: %v", tc.engine, err)
		}
		q, err := d.buildLatestRowSQL("device_status", []string{"temp"}, "id", "")
		if err != nil || !strings.Contains(q, tc.wantTop) || !strings.Contains(q, tc.wantQuote) {
			t.Fatalf("%s latestRow SQL=%q err=%v", tc.engine, q, err)
		}
		if got := d.placeholder(1); got != tc.wantParam {
			t.Fatalf("%s placeholder(1)=%q want %q", tc.engine, got, tc.wantParam)
		}
	}
}

func TestRDBFourModesStaleQualityCursorAndIntrospect(t *testing.T) {
	dbPath, devDB := createMockDeviceSQLite(t)
	nowMs := time.Now().UnixMilli()
	oldMs := nowMs - 120_000 // 2 minutes ago (stale)

	_, err := devDB.Exec(`INSERT INTO device_status(update_time, temp, running, extra_json) VALUES (?, 82.5, 1, '{"vibration":3.4}')`, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = devDB.Exec(`INSERT INTO inspect_log(created_at, sn, voltage, pass_flag) VALUES (?, 'SN-01', 24.1, 1), (?, 'SN-02', 24.5, 0)`, nowMs-2000, nowMs-1000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = devDB.Exec(`INSERT INTO realtime_tags(tag_name, tag_value, update_time) VALUES ('Oven_Temp', '185.5', ?), ('Line_Run', 'true', ?)`, nowMs, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Mode A: latest_row + JSON path + scaling + Test() + Read-only Write() block
	chLatest := Channel{
		ID: "ch-rdb-latest", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine": "sqlite", "filePath": dbPath, "queryMode": "latest_row",
			"table": "device_status", "orderByColumn": "id", "timestampColumn": "update_time", "staleTimeoutSec": 60,
		},
	}
	tagsLatest := []Tag{
		{ID: "t-temp", ChannelID: chLatest.ID, Name: "Temp", Address: "col:temp", DataType: "Float", Scale: 1},
		{ID: "t-run", ChannelID: chLatest.ID, Name: "Run", Address: "col:running", DataType: "Bool"},
		{ID: "t-vib", ChannelID: chLatest.ID, Name: "Vib", Address: "col:extra_json#vibration", DataType: "Float", Scale: 10, Offset: 1},
	}
	drvLatest := newRDBDriver(chLatest, tagsLatest, func(Sample) {}, func(ChannelStatus) {})
	if err := drvLatest.Test(ctx, tagsLatest); err != nil {
		t.Fatalf("latest_row Test failed: %v", err)
	}
	if err := drvLatest.Write(ctx, tagsLatest[0], NumberValue(1)); err == nil {
		t.Fatal("expected Write() to be rejected in read-only mode")
	}
	samples, err := drvLatest.Read(ctx, tagsLatest)
	if err != nil || len(samples) != 3 {
		t.Fatalf("latest_row Read: samples=%+v err=%v", samples, err)
	}
	if *samples[0].Value.Number != 82.5 || !*samples[1].Value.Bool || *samples[2].Value.Number != 35.0 || samples[0].Quality != QualityGood {
		t.Fatalf("unexpected latest_row values/quality: %+v", samples)
	}

	// Simulate frozen device (timestamp 120s old > staleTimeoutSec=60) → QualityUncertain
	_, _ = devDB.Exec(`UPDATE device_status SET update_time = ?`, oldMs)
	staleSamples, err := drvLatest.Read(ctx, tagsLatest)
	if err != nil || len(staleSamples) != 3 || staleSamples[0].Quality != QualityUncertain {
		t.Fatalf("expected QualityUncertain on stale row, got %+v err=%v", staleSamples, err)
	}
	_ = drvLatest.Stop(ctx)

	// 2. Mode B: incremental cursor with persistence across restart (zero missed rows)
	cursors := &memCursorStore{}
	SetRDBCursorStore(cursors)
	t.Cleanup(func() { SetRDBCursorStore(nil) })

	chInc := Channel{
		ID: "ch-rdb-inc", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine": "sqlite", "filePath": dbPath, "queryMode": "incremental",
			"table": "inspect_log", "cursorColumn": "id", "startFrom": "beginning",
			"timestampColumn": "created_at", "batchSize": 50,
		},
	}
	tagsInc := []Tag{
		{ID: "t-sn", ChannelID: chInc.ID, Name: "SN", Address: "col:sn", DataType: "String"},
		{ID: "t-volt", ChannelID: chInc.ID, Name: "Volt", Address: "col:voltage", DataType: "Float", Scale: 1},
	}
	drvInc1 := newRDBDriver(chInc, tagsInc, func(Sample) {}, func(ChannelStatus) {})
	s1, err := drvInc1.Read(ctx, tagsInc)
	if err != nil || len(s1) != 4 { // 2 rows × 2 tags
		t.Fatalf("incremental initial read expected 4 samples (2 rows), got %d err=%v", len(s1), err)
	}
	_ = drvInc1.Stop(ctx)

	// Insert 3rd row, create a brand-new driver instance (simulating gateway restart)
	_, _ = devDB.Exec(`INSERT INTO inspect_log(created_at, sn, voltage, pass_flag) VALUES (?, 'SN-03', 24.9, 1)`, nowMs)
	drvInc2 := newRDBDriver(chInc, tagsInc, func(Sample) {}, func(ChannelStatus) {})
	s2, err := drvInc2.Read(ctx, tagsInc)
	if err != nil || len(s2) != 2 || *s2[0].Value.String != "SN-03" || *s2[1].Value.Number != 24.9 {
		t.Fatalf("incremental post-restart read expected only SN-03 (2 samples), got %+v err=%v", s2, err)
	}
	_ = drvInc2.Stop(ctx)

	// 3. Mode C: key_value (EAV vertical tag table)
	chKV := Channel{
		ID: "ch-rdb-kv", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine": "sqlite", "filePath": dbPath, "queryMode": "key_value",
			"table": "realtime_tags", "keyColumn": "tag_name", "valueColumn": "tag_value", "timestampColumn": "update_time",
		},
	}
	tagsKV := []Tag{
		{ID: "kv-t1", ChannelID: chKV.ID, Name: "Oven", Address: "kv:Oven_Temp", DataType: "Float", Scale: 1},
		{ID: "kv-t2", ChannelID: chKV.ID, Name: "Run", Address: "kv:Line_Run", DataType: "Bool"},
	}
	drvKV := newRDBDriver(chKV, tagsKV, func(Sample) {}, func(ChannelStatus) {})
	sKV, err := drvKV.Read(ctx, tagsKV)
	if err != nil || len(sKV) != 2 {
		t.Fatalf("key_value read failed: %+v err=%v", sKV, err)
	}
	_ = drvKV.Stop(ctx)

	// 4. Mode D: custom_sql
	chCustom := Channel{
		ID: "ch-rdb-custom", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine": "sqlite", "filePath": dbPath, "queryMode": "custom_sql",
			"customSql": "SELECT COUNT(*) AS total_sn, MAX(voltage) AS max_v FROM inspect_log",
		},
	}
	tagsCustom := []Tag{
		{ID: "c-cnt", ChannelID: chCustom.ID, Name: "Total", Address: "col:total_sn", DataType: "Int32", Scale: 1},
		{ID: "c-max", ChannelID: chCustom.ID, Name: "MaxV", Address: "col:max_v", DataType: "Float", Scale: 1},
	}
	drvCustom := newRDBDriver(chCustom, tagsCustom, func(Sample) {}, func(ChannelStatus) {})
	sCustom, err := drvCustom.Read(ctx, tagsCustom)
	if err != nil || len(sCustom) != 2 || *sCustom[0].Value.Number != 3 || *sCustom[1].Value.Number != 24.9 {
		t.Fatalf("custom_sql read failed: %+v err=%v", sCustom, err)
	}
	_ = drvCustom.Stop(ctx)

	// 5. IntrospectRDB: list tables & preview columns with type inference
	tblList, err := IntrospectRDB(ctx, chLatest, "")
	if err != nil || len(tblList.Tables) != 3 {
		t.Fatalf("IntrospectRDB tables expected 3, got %+v err=%v", tblList, err)
	}
	colInfo, err := IntrospectRDB(ctx, chLatest, "inspect_log")
	if err != nil || len(colInfo.Columns) != 5 || len(colInfo.Preview) != 3 {
		t.Fatalf("IntrospectRDB columns failed: %+v err=%v", colInfo, err)
	}
}

func writeTestSelfSignedCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "FactoryBridge-Test-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "plant-ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return caPath
}

func TestRDBOracleDialectAndCustomTLS(t *testing.T) {
	caPath := writeTestSelfSignedCA(t)

	// 1. Oracle dialect SQL / placeholders / DSN
	ora, err := getRDBDialect("oracle")
	if err != nil || ora.driverName != "oracle" {
		t.Fatalf("oracle dialect failed: %+v err=%v", ora, err)
	}
	if ora.placeholder(1) != ":1" || ora.placeholder(2) != ":2" {
		t.Fatalf("unexpected oracle placeholders: %s %s", ora.placeholder(1), ora.placeholder(2))
	}
	latestSQL, err := ora.buildLatestRowSQL("AOI_STATUS", []string{"TEMP", "PRESSURE"}, "ID", "LINE_ID = 1")
	if err != nil || !strings.Contains(latestSQL, "WHERE ROWNUM <= 1") || !strings.Contains(latestSQL, `"TEMP"`) {
		t.Fatalf("unexpected oracle latest SQL: %s err=%v", latestSQL, err)
	}
	incSQL, err := ora.buildIncrementalSQL("INSPECT_LOG", []string{"ID", "VOLTAGE"}, "ID", true, 50, "")
	if err != nil || !strings.Contains(incSQL, `"ID" > :1`) || !strings.Contains(incSQL, "WHERE ROWNUM <= 50") {
		t.Fatalf("unexpected oracle incremental SQL: %s err=%v", incSQL, err)
	}
	tblSQL, _ := ora.listTablesSQL("ORCL")
	if !strings.Contains(tblSQL, "user_tables") || !strings.Contains(tblSQL, "user_views") {
		t.Fatalf("unexpected oracle listTablesSQL: %s", tblSQL)
	}
	oraDSN, err := ora.buildDSN(Channel{Host: "10.0.0.50", Port: 1521}, rdbConfig{
		Engine: "oracle", Database: "XEPDB1", Username: "mes_ro", Password: "secret", SSLMode: "verify-full", TLSCAPath: "/opt/wallet", QueryTimeoutSec: 5,
	})
	if err != nil || !strings.HasPrefix(oraDSN, "oracle://") || !strings.Contains(oraDSN, "SSL=true") || !strings.Contains(oraDSN, "WALLET=") {
		t.Fatalf("unexpected oracle DSN: %s err=%v", oraDSN, err)
	}

	// 2. Custom CA TLS for MySQL / Postgres / MSSQL
	my, _ := getRDBDialect("mysql")
	myDSN, err := my.buildDSN(Channel{Host: "10.0.0.10", Port: 3306}, rdbConfig{
		Engine: "mysql", Database: "plc_db", Username: "ro", Password: "pw", SSLMode: "verify-full", TLSCAPath: caPath, TLSServerName: "db.plant.local", QueryTimeoutSec: 5,
	})
	if err != nil || !strings.Contains(myDSN, "tls=rdb-tls-") {
		t.Fatalf("expected custom registered MySQL TLS config, got %s err=%v", myDSN, err)
	}

	pg, _ := getRDBDialect("postgres")
	pgDSN, err := pg.buildDSN(Channel{Host: "10.0.0.20", Port: 5432}, rdbConfig{
		Engine: "postgres", Database: "mes", Username: "ro", Password: "pw", SSLMode: "verify-full", TLSCAPath: caPath, QueryTimeoutSec: 5,
	})
	if err != nil || !strings.Contains(pgDSN, "sslmode=verify-full") || !strings.Contains(pgDSN, "sslrootcert=") {
		t.Fatalf("unexpected postgres TLS DSN: %s err=%v", pgDSN, err)
	}

	ms, _ := getRDBDialect("mssql")
	msDSN, err := ms.buildDSN(Channel{Host: "10.0.0.30", Port: 1433}, rdbConfig{
		Engine: "mssql", Database: "scada", Username: "ro", Password: "pw", SSLMode: "verify-full", TLSCAPath: caPath, TLSServerName: "sql.plant.local", QueryTimeoutSec: 5,
	})
	if err != nil || !strings.Contains(msDSN, "encrypt=true") || !strings.Contains(msDSN, "certificate=") || !strings.Contains(msDSN, "HostNameInCertificate=sql.plant.local") {
		t.Fatalf("unexpected mssql TLS DSN: %s err=%v", msDSN, err)
	}

	// 3. Invalid PEM must fail cleanly
	badCA := filepath.Join(t.TempDir(), "bad.pem")
	_ = os.WriteFile(badCA, []byte("not-a-valid-pem"), 0o600)
	if _, err := buildRDBTLSConfig("require", badCA, ""); err == nil {
		t.Fatalf("expected error for invalid PEM CA file")
	}
}

func TestRDBWriteTemplateGuardAndSQLiteWriteBack(t *testing.T) {
	// 1. Guard allow & block cases
	validTemplates := []string{
		`INSERT INTO cmd_queue (tag_name, addr, val, created_at) VALUES ({{tag}}, {{address}}, {{value}}, {{ts}})`,
		`UPDATE device_setpoints SET target_val = {{value}}, updated_at = {{ts}} WHERE tag_key = {{address}};`,
	}
	for _, tpl := range validTemplates {
		if _, err := ValidateRDBWriteTemplate(tpl); err != nil {
			t.Fatalf("expected valid write template %q, got err=%v", tpl, err)
		}
	}
	blockedTemplates := []string{
		``,
		`SELECT {{value}}`,
		`UPDATE device_setpoints SET target_val = {{value}}`, // missing WHERE!
		`DELETE FROM cmd_queue WHERE id = {{value}}`,
		`DROP TABLE device_setpoints`,
		`INSERT INTO cmd_queue VALUES ({{value}}); DROP TABLE x`,
		`INSERT INTO cmd_queue VALUES (123)`, // missing {{value}}
		`INSERT INTO cmd_queue VALUES ({{value}}, {{evil}})`,
		`/* INSERT INTO a */ DELETE FROM b WHERE id = {{value}}`,
	}
	for _, tpl := range blockedTemplates {
		if _, err := ValidateRDBWriteTemplate(tpl); err == nil {
			t.Fatalf("expected write template %q to be BLOCKED", tpl)
		}
	}

	// 2. Dialect placeholder compilation
	ora, _ := getRDBDialect("oracle")
	sqlOra, argsOra, err := CompileRDBWriteTemplate(
		`UPDATE SP SET VAL = {{value}} WHERE TAG = {{tag}} AND KEY = {{address}}`,
		ora,
		Tag{Name: "Line1.TempSP", Address: "col:temp_sp"},
		NumberValue(88.5),
		time.Unix(1700000000, 0).UTC(),
	)
	if err != nil || sqlOra != `UPDATE SP SET VAL = :1 WHERE TAG = :2 AND KEY = :3` || len(argsOra) != 3 || argsOra[0] != 88.5 || argsOra[1] != "Line1.TempSP" || argsOra[2] != "temp_sp" {
		t.Fatalf("unexpected compiled oracle write SQL: %s args=%v err=%v", sqlOra, argsOra, err)
	}

	// 3. Real SQLite end-to-end UPDATE + INSERT write-back + readable SQL frame notes
	dbPath := filepath.Join(t.TempDir(), "device_writeback.db")
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`
		CREATE TABLE device_status (id INTEGER PRIMARY KEY, temp REAL);
		INSERT INTO device_status VALUES (1, 70.0);
		CREATE TABLE cmd_log (id INTEGER PRIMARY KEY AUTOINCREMENT, tag_name TEXT, addr TEXT, val REAL, ts TEXT);
	`); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ClearFrames("ch-rdb-wb")
	chWB := Channel{
		ID: "ch-rdb-wb", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine":         "sqlite",
			"filePath":         dbPath,
			"queryMode":        "latest_row",
			"table":            "device_status",
			"orderByColumn":    "id",
			"writeEnabled":     true,
			"writeSqlTemplate": "UPDATE device_status SET temp = {{value}} WHERE id = 1",
		},
	}
	tags := []Tag{{ID: "t-temp", ChannelID: chWB.ID, Name: "Dev.Temp", Address: "col:temp", DataType: "Float", Scale: 1}}
	drv := newRDBDriver(chWB, tags, func(Sample) {}, func(ChannelStatus) {})
	defer drv.Stop(ctx)

	if err := drv.Write(ctx, tags[0], NumberValue(93.75)); err != nil {
		t.Fatalf("controlled UPDATE write failed: %v", err)
	}
	samples, err := drv.Read(ctx, tags)
	if err != nil || len(samples) != 1 || *samples[0].Value.Number != 93.75 {
		t.Fatalf("expected read-back 93.75 after write, got %+v err=%v", samples, err)
	}
	frames := Frames(chWB.ID, 10, "")
	foundWriteNote := false
	for _, f := range frames {
		if strings.Contains(f.Note, "WRITE OK rowsAffected=1") {
			foundWriteNote = true
		}
	}
	if !foundWriteNote {
		t.Fatalf("expected readable SQL WRITE frame note, got frames=%+v", frames)
	}

	// INSERT command log template
	chIns := Channel{
		ID: "ch-rdb-ins", Protocol: ProtocolSQLRDB, Enabled: true,
		Params: map[string]any{
			"dbEngine":         "sqlite",
			"filePath":         dbPath,
			"queryMode":        "latest_row",
			"table":            "device_status",
			"writeEnabled":     true,
			"writeSqlTemplate": "INSERT INTO cmd_log (tag_name, addr, val, ts) VALUES ({{tag}}, {{address}}, {{value}}, {{ts}})",
		},
	}
	drvIns := newRDBDriver(chIns, tags, func(Sample) {}, func(ChannelStatus) {})
	defer drvIns.Stop(ctx)
	if err := drvIns.Write(ctx, tags[0], NumberValue(105.25)); err != nil {
		t.Fatalf("controlled INSERT write failed: %v", err)
	}
	var gotTag, gotAddr string
	var gotVal float64
	if err := rawDB.QueryRow(`SELECT tag_name, addr, val FROM cmd_log ORDER BY id DESC LIMIT 1`).Scan(&gotTag, &gotAddr, &gotVal); err != nil {
		t.Fatal(err)
	}
	if gotTag != "Dev.Temp" || gotAddr != "temp" || gotVal != 105.25 {
		t.Fatalf("unexpected inserted row: %s %s %v", gotTag, gotAddr, gotVal)
	}
}
