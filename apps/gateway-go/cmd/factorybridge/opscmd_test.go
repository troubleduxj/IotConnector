package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/factorybridge/iotconnector/gateway-go/internal/config"
	"github.com/factorybridge/iotconnector/gateway-go/internal/db"
	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestBackupRestoreAndDoctorRoundTrip(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()

	// Seed SQLite + encrypted config + master.key + self-signed cert.
	database, err := db.Open(ctx, srcDir)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	store := config.NewStoreDB(srcDir, database)
	if _, err := store.EnableAtRestEncryption(); err != nil {
		t.Fatalf("enable encryption: %v", err)
	}
	cfg := config.Config{
		Channels: []domain.Channel{{
			ID: "ch-ops", Name: "OpsPLC", Protocol: "Modbus TCP", Host: "10.0.0.5", Port: 502, Enabled: true,
			Params: map[string]any{"password": "top-secret-password"},
		}},
		Tags: []domain.Tag{{ID: "t1", ChannelID: "ch-ops", Name: "T1", Address: "40001"}},
	}
	if err := store.SaveAs(cfg, "ops-test"); err != nil {
		t.Fatalf("save config: %v", err)
	}
	_ = database.Close()

	if _, _, _, err := loadOrCreateCert("", "", srcDir, "127.0.0.1"); err != nil {
		t.Fatalf("create selfsigned cert: %v", err)
	}

	// 1. Run doctor --json on srcDir.
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"doctor", "--data-dir", srcDir, "--json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("doctor exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var docRes struct {
		OK     bool          `json:"ok"`
		Checks []doctorCheck `json:"checks"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &docRes); err != nil || !docRes.OK || len(docRes.Checks) < 5 {
		t.Fatalf("unexpected doctor JSON: %s (%v)", stdout.String(), err)
	}

	// 2. Run backup.
	archivePath := filepath.Join(t.TempDir(), "fb-backup.tar.gz")
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"backup", "--data-dir", srcDir, "--out", archivePath}, &stdout, &stderr); code != exitOK {
		t.Fatalf("backup exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 3. Restore into a fresh directory and confirm decrypted secret matches!
	dstDir := filepath.Join(t.TempDir(), "restored")
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"restore", "--data-dir", dstDir, "--in", archivePath}, &stdout, &stderr); code != exitOK {
		t.Fatalf("restore exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// Restoring again without --force must fail safely.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"restore", "--data-dir", dstDir, "--in", archivePath}, &stdout, &stderr); code == exitOK {
		t.Fatalf("expected restore without --force to fail on existing gateway.db")
	}

	db2, err := db.Open(ctx, dstDir)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer db2.Close()
	store2 := config.NewStoreDB(dstDir, db2)
	loaded, err := store2.Load()
	if err != nil {
		t.Fatalf("load restored encrypted config: %v", err)
	}
	if len(loaded.Channels) != 1 || loaded.Channels[0].Params["password"] != "top-secret-password" {
		t.Fatalf("restored channel/secret mismatch: %+v", loaded.Channels)
	}
}

func TestHealthcheckCommand(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okSrv.Close()

	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"healthcheck", "--url", okSrv.URL}, &stdout, &stderr); code != exitOK {
		t.Fatalf("healthcheck healthy exit=%d stderr=%s", code, stderr.String())
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"healthcheck", "--url", badSrv.URL}, &stdout, &stderr); code == exitOK {
		t.Fatal("expected unhealthy server to fail healthcheck")
	}
}

func TestTLSCertReloaderHotReload(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	writeCert := func(cn string, validDays int) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Duration(validDays) * 24 * time.Hour),
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeCert("cert-v1", 60)
	initial, _, _, err := loadOrCreateCert(certFile, keyFile, dir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	reloader := newCertReloader(certFile, keyFile, initial)
	reloader.checkEvery = 0 // check immediately in test

	// Rotate certificate on disk with bumped mtime.
	writeCert("cert-v2", 180)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(certFile, future, future)
	_ = os.Chtimes(keyFile, future, future)

	got, err := reloader.GetCertificate(nil)
	if err != nil || got == nil {
		t.Fatalf("GetCertificate failed: %v", err)
	}
	leaf, err := x509.ParseCertificate(got.Certificate[0])
	if err != nil || leaf.Subject.CommonName != "cert-v2" {
		t.Fatalf("expected hot-reloaded cert-v2, got CN=%q err=%v", leaf.Subject.CommonName, err)
	}
	secs, ok := reloader.ExpirySeconds()
	if !ok || secs < float64(170*86400) {
		t.Fatalf("expected ~180 days expiry seconds, got %v (ok=%v)", secs, ok)
	}
	if !strings.Contains(leaf.Subject.CommonName, "v2") {
		t.Fatal("unexpected CN")
	}
}
