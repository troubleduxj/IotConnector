package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
)

// --- 1. factorybridge healthcheck ---

func cmdHealthcheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetURL := fs.String("url", "http://127.0.0.1:18080/api/health", "健康检查 URL")
	insecure := fs.Bool("insecure", false, "跳过 HTTPS 自签名证书校验（如容器内访问 127.0.0.1 HTTPS）")
	timeoutSec := fs.Int("timeout", 5, "超时秒数")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if *timeoutSec < 1 {
		*timeoutSec = 5
	}
	if err := runHealthcheck(*targetURL, *insecure, time.Duration(*timeoutSec)*time.Second); err != nil {
		fmt.Fprintf(stderr, "healthcheck failed: %v\n", err)
		return exitError
	}
	fmt.Fprintln(stdout, "ok")
	return exitOK
}

func runHealthcheck(targetURL string, insecure bool, timeout time.Duration) error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // Explicit local container self-signed health probe
	}
	client := &http.Client{Transport: tr, Timeout: timeout}
	resp, err := client.Get(targetURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&payload); err != nil {
		return fmt.Errorf("decode health response: %w", err)
	}
	if !payload.OK {
		return errors.New("health response ok=false")
	}
	return nil
}

// --- 2. factorybridge backup (hot online SQLite VACUUM INTO + SHA256SUMS manifest) ---

func cmdBackup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", setting("dataDir", defaultDataDir()), "数据目录；环境变量 FB_DATA_DIR")
	outPath := fs.String("out", "", "输出备份包路径（.tar.gz），留空默认生成在当前目录")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if resolved, err := dataDirFlag(fs, *dataDir, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return exitConfig
	} else {
		*dataDir = resolved
	}
	out := strings.TrimSpace(*outPath)
	if out == "" {
		out = fmt.Sprintf("factorybridge-backup-%s.tar.gz", time.Now().Format("20060102-150405"))
	}
	summary, err := runBackup(context.Background(), *dataDir, out)
	if err != nil {
		fmt.Fprintf(stderr, "backup failed: %v\n", err)
		return exitError
	}
	fmt.Fprintf(stdout, "备份成功：%s（含 %d 个文件，SHA256: %s）\n", out, summary.FileCount, summary.ArchiveSHA256)
	return exitOK
}

type backupSummary struct {
	FileCount     int
	ArchiveSHA256 string
}

func runBackup(ctx context.Context, dataDir, outPath string) (backupSummary, error) {
	if fi, err := os.Stat(dataDir); err != nil || !fi.IsDir() {
		return backupSummary{}, fmt.Errorf("data directory does not exist: %s", dataDir)
	}
	stageDir, err := os.MkdirTemp("", "fb-backup-*")
	if err != nil {
		return backupSummary{}, err
	}
	defer os.RemoveAll(stageDir)

	// 1. Consistent online SQLite snapshot via VACUUM INTO (safe while gateway is running in WAL mode).
	dbSrc := filepath.Join(dataDir, db.FileName)
	if _, err := os.Stat(dbSrc); err == nil {
		snapDst := filepath.Join(stageDir, db.FileName)
		database, err := db.OpenPath(ctx, dbSrc)
		if err != nil {
			return backupSummary{}, fmt.Errorf("open gateway.db for hot snapshot: %w", err)
		}
		_, vacErr := database.ExecContext(ctx, `VACUUM INTO ?`, filepath.ToSlash(snapDst))
		_ = database.Close()
		if vacErr != nil {
			return backupSummary{}, fmt.Errorf("SQLite VACUUM INTO snapshot failed: %w", vacErr)
		}
	}

	// 2. Copy single config/key files if present.
	for _, rel := range []string{"config.json", config.MasterKeyFileName} {
		src := filepath.Join(dataDir, rel)
		if _, err := os.Stat(src); err == nil {
			if err := copyRegularFile(src, filepath.Join(stageDir, rel)); err != nil {
				return backupSummary{}, err
			}
		}
	}

	// 3. Copy tls/ and certs/ directories if present.
	for _, sub := range []string{"tls", "certs"} {
		srcDir := filepath.Join(dataDir, sub)
		if fi, err := os.Stat(srcDir); err == nil && fi.IsDir() {
			if err := copyDirRecursive(srcDir, filepath.Join(stageDir, sub)); err != nil {
				return backupSummary{}, err
			}
		}
	}

	// 4. Collect staged files and compute SHA256SUMS manifest.
	var relFiles []string
	err = filepath.WalkDir(stageDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(stageDir, p)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return backupSummary{}, err
	}
	if len(relFiles) == 0 {
		return backupSummary{}, fmt.Errorf("no state files found in %s", dataDir)
	}
	sort.Strings(relFiles)

	var manifest strings.Builder
	for _, rel := range relFiles {
		sum, err := fileSHA256(filepath.Join(stageDir, filepath.FromSlash(rel)))
		if err != nil {
			return backupSummary{}, err
		}
		fmt.Fprintf(&manifest, "%s  %s\n", sum, rel)
	}
	manifestPath := filepath.Join(stageDir, "SHA256SUMS")
	if err := os.WriteFile(manifestPath, []byte(manifest.String()), 0o640); err != nil {
		return backupSummary{}, err
	}
	allEntries := append(append([]string(nil), relFiles...), "SHA256SUMS")

	// 5. Write .tar.gz atomically.
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil && filepath.Dir(outPath) != "." {
		return backupSummary{}, err
	}
	tmpOut := outPath + ".tmp"
	f, err := os.OpenFile(tmpOut, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return backupSummary{}, err
	}
	archiveHash := sha256.New()
	mw := io.MultiWriter(f, archiveHash)
	gz := gzip.NewWriter(mw)
	tw := tar.NewWriter(gz)

	writeErr := func() error {
		for _, rel := range allEntries {
			full := filepath.Join(stageDir, filepath.FromSlash(rel))
			info, err := os.Stat(full)
			if err != nil {
				return err
			}
			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = rel
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			in, err := os.Open(full)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(tw, in)
			_ = in.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		return f.Close()
	}()
	if writeErr != nil {
		_ = f.Close()
		_ = os.Remove(tmpOut)
		return backupSummary{}, writeErr
	}
	if err := os.Rename(tmpOut, outPath); err != nil {
		_ = os.Remove(tmpOut)
		return backupSummary{}, err
	}
	return backupSummary{
		FileCount:     len(relFiles),
		ArchiveSHA256: hex.EncodeToString(archiveHash.Sum(nil)),
	}, nil
}

// --- 3. factorybridge restore (verifies SHA256SUMS + blocks path traversal) ---

func cmdRestore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", setting("dataDir", defaultDataDir()), "目标数据目录；环境变量 FB_DATA_DIR")
	inPath := fs.String("in", "", "备份归档路径（.tar.gz）")
	force := fs.Bool("force", false, "目标目录已有 gateway.db 时强制覆盖（请先停止运行中的网关服务）")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if strings.TrimSpace(*inPath) == "" {
		fmt.Fprintln(stderr, "restore: 必须指定 --in <备份文件.tar.gz>")
		return exitUsage
	}
	if resolved, err := dataDirFlag(fs, *dataDir, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return exitConfig
	} else {
		*dataDir = resolved
	}
	count, err := runRestore(*inPath, *dataDir, *force)
	if err != nil {
		fmt.Fprintf(stderr, "restore failed: %v\n", err)
		return exitError
	}
	fmt.Fprintf(stdout, "恢复完成：已校验并还原 %d 个文件到 %s\n", count, *dataDir)
	return exitOK
}

func runRestore(archivePath, dataDir string, force bool) (int, error) {
	if !force {
		if _, err := os.Stat(filepath.Join(dataDir, db.FileName)); err == nil {
			return 0, fmt.Errorf("target %s already contains %s; stop the gateway and pass --force to overwrite", dataDir, db.FileName)
		}
	}

	stageDir, err := os.MkdirTemp("", "fb-restore-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(stageDir)

	f, err := os.Open(archivePath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("open gzip archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	extracted := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleanRel := filepath.ToSlash(filepath.Clean(hdr.Name))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "/") || strings.HasPrefix(cleanRel, "../") || strings.Contains(cleanRel, "/../") {
			return 0, fmt.Errorf("illegal archive path: %q", hdr.Name)
		}
		dst := filepath.Join(stageDir, filepath.FromSlash(cleanRel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return 0, err
		}
		mode := os.FileMode(0o640)
		if strings.HasSuffix(cleanRel, ".key") {
			mode = 0o600
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			return 0, err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, 2<<30)); err != nil {
			_ = out.Close()
			return 0, err
		}
		if err := out.Close(); err != nil {
			return 0, err
		}
		extracted[cleanRel] = true
	}

	// Verify SHA256SUMS manifest strictly.
	manifestFile, err := os.Open(filepath.Join(stageDir, "SHA256SUMS"))
	if err != nil {
		return 0, errors.New("backup archive missing SHA256SUMS manifest")
	}
	expected := map[string]string{}
	sc := bufio.NewScanner(manifestFile)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			_ = manifestFile.Close()
			return 0, fmt.Errorf("malformed SHA256SUMS line: %q", line)
		}
		expected[parts[1]] = parts[0]
	}
	_ = manifestFile.Close()
	if len(expected) == 0 {
		return 0, errors.New("backup SHA256SUMS manifest is empty")
	}
	for rel, wantSum := range expected {
		if !extracted[rel] {
			return 0, fmt.Errorf("backup missing file listed in SHA256SUMS: %s", rel)
		}
		gotSum, err := fileSHA256(filepath.Join(stageDir, filepath.FromSlash(rel)))
		if err != nil {
			return 0, err
		}
		if !strings.EqualFold(gotSum, wantSum) {
			return 0, fmt.Errorf("checksum mismatch for %s (archive corrupted or tampered)", rel)
		}
	}

	// Remove stale SQLite WAL/SHM sidecars before restoring consistent snapshot.
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return 0, err
	}
	for _, sidecar := range []string{db.FileName + "-wal", db.FileName + "-shm"} {
		_ = os.Remove(filepath.Join(dataDir, sidecar))
	}

	restored := 0
	for rel := range expected {
		src := filepath.Join(stageDir, filepath.FromSlash(rel))
		dst := filepath.Join(dataDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return restored, err
		}
		if err := copyRegularFile(src, dst); err != nil {
			return restored, err
		}
		if strings.HasSuffix(rel, ".key") {
			_ = os.Chmod(dst, 0o600)
		}
		restored++
	}
	return restored, nil
}

// --- 4. factorybridge doctor (pre-flight & field diagnostics) ---

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail
	Detail string `json:"detail"`
}

func cmdDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", setting("dataDir", defaultDataDir()), "数据目录；环境变量 FB_DATA_DIR")
	port := fs.Int("port", settingInt("port", 18080), "网关端口；环境变量 FB_PORT")
	tlsCert := fs.String("tls-cert", setting("tlsCert", ""), "TLS 证书路径（留空则检查数据目录自签名证书）")
	asJSON := fs.Bool("json", false, "以 JSON 输出检查结果")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	if resolved, err := dataDirFlag(fs, *dataDir, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return exitConfig
	} else {
		*dataDir = resolved
	}

	checks := runDoctor(context.Background(), *dataDir, *port, *tlsCert)
	failed := 0
	for _, c := range checks {
		if c.Status == "fail" {
			failed++
		}
	}
	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(map[string]any{
			"ok":     failed == 0,
			"checks": checks,
		})
	} else {
		for _, c := range checks {
			tag := "[OK]  "
			if c.Status == "warn" {
				tag = "[WARN]"
			} else if c.Status == "fail" {
				tag = "[FAIL]"
			}
			fmt.Fprintf(stdout, "%s %-18s %s\n", tag, c.Name, c.Detail)
		}
	}
	if failed > 0 {
		return exitError
	}
	return exitOK
}

func runDoctor(ctx context.Context, dataDir string, port int, tlsCert string) []doctorCheck {
	checks := make([]doctorCheck, 0, 6)

	// 1. Data directory exists & writable
	if fi, err := os.Stat(dataDir); err != nil {
		checks = append(checks, doctorCheck{Name: "data_dir", Status: "warn", Detail: fmt.Sprintf("directory does not exist yet: %s", dataDir)})
	} else if !fi.IsDir() {
		checks = append(checks, doctorCheck{Name: "data_dir", Status: "fail", Detail: fmt.Sprintf("path is not a directory: %s", dataDir)})
	} else {
		probe, err := os.CreateTemp(dataDir, ".doctor-*")
		if err != nil {
			checks = append(checks, doctorCheck{Name: "data_dir", Status: "fail", Detail: fmt.Sprintf("not writable: %v", err)})
		} else {
			pName := probe.Name()
			_ = probe.Close()
			_ = os.Remove(pName)
			checks = append(checks, doctorCheck{Name: "data_dir", Status: "ok", Detail: fmt.Sprintf("writable (%s)", dataDir)})
		}
	}

	// 2. Master key / at-rest encryption
	if c, src, err := config.LoadOrCreateMasterKey(dataDir, false); err != nil {
		checks = append(checks, doctorCheck{Name: "master_key", Status: "fail", Detail: err.Error()})
	} else if c != nil {
		checks = append(checks, doctorCheck{Name: "master_key", Status: "ok", Detail: fmt.Sprintf("at-rest encryption active (%s)", src)})
	} else {
		checks = append(checks, doctorCheck{Name: "master_key", Status: "warn", Detail: "master.key not initialized yet (will auto-generate on first gateway start)"})
	}

	// 3. SQLite integrity + user/admin count
	dbPath := filepath.Join(dataDir, db.FileName)
	if _, err := os.Stat(dbPath); err != nil {
		checks = append(checks, doctorCheck{Name: "sqlite_db", Status: "warn", Detail: "gateway.db not found yet"})
	} else if database, err := db.OpenPath(ctx, dbPath); err != nil {
		checks = append(checks, doctorCheck{Name: "sqlite_db", Status: "fail", Detail: fmt.Sprintf("open failed: %v", err)})
	} else {
		var integrity string
		if err := database.RO().QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
			checks = append(checks, doctorCheck{Name: "sqlite_db", Status: "fail", Detail: fmt.Sprintf("integrity_check=%q err=%v", integrity, err)})
		} else {
			var admins, totalUsers, cfgVersions int
			_ = database.RO().QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&totalUsers)
			_ = database.RO().QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0`).Scan(&admins)
			_ = database.RO().QueryRowContext(ctx, `SELECT COUNT(*) FROM config_versions`).Scan(&cfgVersions)
			status := "ok"
			if admins == 0 {
				status = "warn"
			}
			checks = append(checks, doctorCheck{
				Name:   "sqlite_db",
				Status: status,
				Detail: fmt.Sprintf("integrity=ok, users=%d (active admins=%d), config_versions=%d", totalUsers, admins, cfgVersions),
			})
		}

		// 4. Config load & decrypt check
		store := config.NewStoreDB(dataDir, database)
		if cfg, err := store.Load(); err != nil {
			checks = append(checks, doctorCheck{Name: "config", Status: "fail", Detail: fmt.Sprintf("load/decrypt failed: %v", err)})
		} else {
			checks = append(checks, doctorCheck{
				Name:   "config",
				Status: "ok",
				Detail: fmt.Sprintf("schema=v%d, channels=%d, tags=%d", cfg.SchemaVersion, len(cfg.Channels), len(cfg.Tags)),
			})
		}
		_ = database.Close()
	}

	// 5. TLS certificate expiry check
	certPath := strings.TrimSpace(tlsCert)
	if certPath == "" {
		certPath = filepath.Join(dataDir, "tls", "selfsigned.crt")
	}
	if pemBytes, err := os.ReadFile(certPath); err != nil {
		if strings.TrimSpace(tlsCert) != "" {
			checks = append(checks, doctorCheck{Name: "tls_cert", Status: "fail", Detail: fmt.Sprintf("cannot read --tls-cert %s: %v", certPath, err)})
		} else {
			checks = append(checks, doctorCheck{Name: "tls_cert", Status: "ok", Detail: "no TLS cert present (loopback HTTP or auto-generated on first non-loopback run)"})
		}
	} else {
		block, _ := pem.Decode(pemBytes)
		if block == nil {
			checks = append(checks, doctorCheck{Name: "tls_cert", Status: "fail", Detail: fmt.Sprintf("invalid PEM in %s", certPath)})
		} else if cert, err := x509.ParseCertificate(block.Bytes); err != nil {
			checks = append(checks, doctorCheck{Name: "tls_cert", Status: "fail", Detail: fmt.Sprintf("parse x509: %v", err)})
		} else {
			daysLeft := int(time.Until(cert.NotAfter).Hours() / 24)
			selfSigned := strings.Contains(cert.Issuer.CommonName, "self-signed")
			switch {
			case time.Now().After(cert.NotAfter):
				checks = append(checks, doctorCheck{Name: "tls_cert", Status: "fail", Detail: fmt.Sprintf("EXPIRED on %s (%s)", cert.NotAfter.Format("2006-01-02"), certPath)})
			case daysLeft < 30:
				checks = append(checks, doctorCheck{Name: "tls_cert", Status: "warn", Detail: fmt.Sprintf("expires in %d days (%s)", daysLeft, certPath)})
			case selfSigned:
				checks = append(checks, doctorCheck{Name: "tls_cert", Status: "warn", Detail: fmt.Sprintf("self-signed cert valid for %d days (use CA-issued cert in production)", daysLeft)})
			default:
				checks = append(checks, doctorCheck{Name: "tls_cert", Status: "ok", Detail: fmt.Sprintf("CA cert valid for %d days (issuer=%s)", daysLeft, cert.Issuer.CommonName)})
			}
		}
	}

	// 6. Local gateway port probe
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
		_ = conn.Close()
		checks = append(checks, doctorCheck{Name: "port_probe", Status: "ok", Detail: fmt.Sprintf("%s is listening", addr)})
	} else {
		checks = append(checks, doctorCheck{Name: "port_probe", Status: "ok", Detail: fmt.Sprintf("%s is free (gateway not currently listening on loopback)", addr)})
	}

	return checks
}

// --- File Helpers ---

func copyRegularFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyDirRecursive(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		return copyRegularFile(p, target)
	})
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
