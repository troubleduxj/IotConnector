package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/factorybridge/iotconnector/gateway-go/internal/domain"
)

func TestAtRestSecretEncryptionLifecycleAndLegacyUpgrade(t *testing.T) {
	database, dir := openTestDB(t)

	// 1. Seed a legacy plaintext config.json with multiple secret fields + ${ENV:...} reference.
	legacy := NewStore(dir)
	seed := Config{
		Channels: []domain.Channel{
			{
				ID: "ch-1", Name: "OPC-1", Protocol: "OPC UA", Host: "10.0.0.10", Port: 4840, Enabled: true,
				Params: map[string]any{
					"password":  "plc-secret-123",
					"apiKey":    "${ENV:MY_EXTERNAL_KEY}",
					"endpoint":  "opc.tcp://10.0.0.10:4840",
				},
			},
		},
		Tags: []domain.Tag{{ID: "t1", ChannelID: "ch-1", Name: "Temp", Address: "ns=2;s=Temp"}},
		Raw: map[string]any{
			"northbound": map[string]any{
				"enabled":   true,
				"password":  "mqtt-pass-999",
				"clientKey": "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----",
			},
			"notifications": map[string]any{
				"dingtalk": map[string]any{
					"webhookUrl": "https://oapi.dingtalk.com/robot/send?access_token=supersecret",
					"secret":     "SEC123456",
				},
			},
		},
	}
	if err := legacy.Save(seed); err != nil {
		t.Fatalf("save legacy plaintext config: %v", err)
	}

	// 2. Open DB store and enable at-rest encryption (auto-generates <dir>/master.key).
	store := NewStoreDB(dir, database)
	src, err := store.EnableAtRestEncryption()
	if err != nil {
		t.Fatalf("EnableAtRestEncryption: %v", err)
	}
	if !strings.HasSuffix(src, MasterKeyFileName) {
		t.Fatalf("expected master.key source, got %q", src)
	}
	if _, err := os.Stat(filepath.Join(dir, MasterKeyFileName)); err != nil {
		t.Fatalf("master.key not created: %v", err)
	}

	// 3. Load upgrades legacy plaintext transparently and keeps runtime values decrypted in memory.
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load with encryption: %v", err)
	}
	if got := loaded.Channels[0].Params["password"]; got != "plc-secret-123" {
		t.Fatalf("decrypted channel password = %v, want plc-secret-123", got)
	}
	if got := loaded.Channels[0].Params["apiKey"]; got != "${ENV:MY_EXTERNAL_KEY}" {
		t.Fatalf("env ref must remain intact, got %v", got)
	}

	// 4. Verify on-disk config.json and DB config_versions contain NO plaintext secrets, only enc:v1:...
	diskBytes, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	diskText := string(diskBytes)
	for _, secret := range []string{"plc-secret-123", "mqtt-pass-999", "BEGIN PRIVATE KEY", "access_token=supersecret", "SEC123456"} {
		if strings.Contains(diskText, secret) {
			t.Fatalf("plaintext secret %q leaked into config.json", secret)
		}
	}
	if !strings.Contains(diskText, SecretEncPrefix) {
		t.Fatalf("expected %q marker in encrypted config.json", SecretEncPrefix)
	}
	if !strings.Contains(diskText, "${ENV:MY_EXTERNAL_KEY}") {
		t.Fatalf("${ENV:...} reference should not be encrypted")
	}

	verBody, err := store.VersionBody(context.Background(), 1)
	if err != nil {
		t.Fatalf("VersionBody: %v", err)
	}
	if strings.Contains(verBody, "plc-secret-123") || !strings.Contains(verBody, SecretEncPrefix) {
		t.Fatalf("config_versions must store encrypted secrets, got %s", verBody)
	}

	// 5. Re-saving semantically identical config does NOT create duplicate version despite random nonces.
	if err := store.SaveAs(loaded, "admin"); err != nil {
		t.Fatalf("SaveAs identical: %v", err)
	}
	versions, _ := store.Versions(context.Background(), 10)
	if len(versions) != 1 {
		t.Fatalf("expected 1 version (semantic dedup), got %d", len(versions))
	}

	// 6. Reopening store automatically detects master.key and decrypts cleanly.
	reopened := NewStoreDB(dir, database)
	reloaded, err := reopened.Load()
	if err != nil {
		t.Fatalf("reopened load: %v", err)
	}
	nb := reloaded.Raw["northbound"].(map[string]any)
	if nb["password"] != "mqtt-pass-999" || !strings.Contains(nb["clientKey"].(string), "BEGIN PRIVATE KEY") {
		t.Fatalf("reloaded northbound secrets mismatch: %+v", nb)
	}

	// 7. Wrong master key fails explicitly instead of silently returning ciphertext as password.
	wrongCipher, err := NewSecretCipher("wrong-key-material")
	if err != nil {
		t.Fatal(err)
	}
	badStore := NewStoreDB(dir, database)
	badStore.SetCipher(wrongCipher, "test-wrong")
	if _, err := badStore.Load(); err == nil {
		t.Fatal("expected error loading encrypted config with wrong master key")
	}
}

func TestEnvMasterKeyTakesPrecedence(t *testing.T) {
	t.Setenv("FB_MASTER_KEY", "enterprise-k8s-injected-passphrase-2026!")
	dir := t.TempDir()
	c, src, err := LoadOrCreateMasterKey(dir, true)
	if err != nil || c == nil || src != "env:FB_MASTER_KEY" {
		t.Fatalf("expected env:FB_MASTER_KEY, got src=%q err=%v", src, err)
	}
	// Should NOT create master.key file when FB_MASTER_KEY env var is supplied.
	if _, err := os.Stat(filepath.Join(dir, MasterKeyFileName)); !os.IsNotExist(err) {
		t.Fatalf("master.key should not be created when FB_MASTER_KEY is set")
	}
	enc, err := c.EncryptString("hello-secret")
	if err != nil || !strings.HasPrefix(enc, SecretEncPrefix) {
		t.Fatalf("encrypt failed: %q %v", enc, err)
	}
	dec, err := c.DecryptString(enc)
	if err != nil || dec != "hello-secret" {
		t.Fatalf("decrypt failed: %q %v", dec, err)
	}
}
