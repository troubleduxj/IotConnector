package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SecretEncPrefix marks AES-256-GCM encrypted secret strings persisted in config.json / config_versions.
	SecretEncPrefix = "enc:v1:"
	// MasterKeyFileName is the auto-generated local master key stored in dataDir when FB_MASTER_KEY is unset.
	MasterKeyFileName = "master.key"
)

var secretKeyNames = map[string]bool{
	"password":          true,
	"secret":            true,
	"token":             true,
	"apikey":            true,
	"ingesttoken":       true,
	"passwordhash":      true,
	"community":         true,
	"webhookurl":        true,
	"clientkey":         true,
	"clientkeypem":      true,
	"privatekey":        true,
	"oauthclientsecret": true,
}

// IsSecretKey reports whether a configuration key holds sensitive credential material
// that must be redacted in read APIs and encrypted at rest.
func IsSecretKey(key string) bool {
	return secretKeyNames[strings.ToLower(strings.TrimSpace(key))]
}

// SecretCipher provides authenticated AES-256-GCM encryption for configuration secrets at rest.
type SecretCipher struct {
	aead cipher.AEAD
}

// NewSecretCipher derives a 256-bit AES-GCM cipher from a hex (64 chars), base64 (32 bytes),
// or arbitrary passphrase string.
func NewSecretCipher(rawKey string) (*SecretCipher, error) {
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" {
		return nil, errors.New("master key must not be empty")
	}
	var keyBytes []byte
	if len(trimmed) == 64 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			keyBytes = decoded
		}
	}
	if len(keyBytes) == 0 {
		if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			keyBytes = decoded
		} else if decoded, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			keyBytes = decoded
		}
	}
	if len(keyBytes) == 0 {
		sum := sha256.Sum256([]byte(trimmed))
		keyBytes = sum[:]
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("init AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init AES-GCM: %w", err)
	}
	return &SecretCipher{aead: aead}, nil
}

// LoadOrCreateMasterKey resolves the gateway master key in order:
// 1. FB_MASTER_KEY environment variable;
// 2. <dataDir>/master.key file;
// 3. Auto-generate a 256-bit random key into <dataDir>/master.key (0600) when createIfMissing is true.
func LoadOrCreateMasterKey(dataDir string, createIfMissing bool) (*SecretCipher, string, error) {
	if envKey := strings.TrimSpace(os.Getenv("FB_MASTER_KEY")); envKey != "" {
		c, err := NewSecretCipher(envKey)
		if err != nil {
			return nil, "", fmt.Errorf("invalid FB_MASTER_KEY: %w", err)
		}
		return c, "env:FB_MASTER_KEY", nil
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, "", nil
	}
	keyPath := filepath.Join(dataDir, MasterKeyFileName)
	if raw, err := os.ReadFile(keyPath); err == nil {
		c, err := NewSecretCipher(string(raw))
		if err != nil {
			return nil, "", fmt.Errorf("invalid %s: %w", keyPath, err)
		}
		return c, keyPath, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("read %s: %w", keyPath, err)
	}

	if !createIfMissing {
		return nil, "", nil
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, "", fmt.Errorf("create dataDir for master key: %w", err)
	}
	var raw [32]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return nil, "", fmt.Errorf("generate master key: %w", err)
	}
	hexKey := hex.EncodeToString(raw[:])
	tmp, err := os.CreateTemp(dataDir, ".master-*.key")
	if err != nil {
		return nil, "", fmt.Errorf("create temp master key: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, "", fmt.Errorf("chmod master key: %w", err)
	}
	if _, err := tmp.WriteString(hexKey + "\n"); err != nil {
		_ = tmp.Close()
		return nil, "", fmt.Errorf("write master key: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, "", fmt.Errorf("sync master key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, "", fmt.Errorf("close master key: %w", err)
	}
	if err := os.Rename(tmpName, keyPath); err != nil {
		return nil, "", fmt.Errorf("install master key: %w", err)
	}
	c, err := NewSecretCipher(hexKey)
	if err != nil {
		return nil, "", err
	}
	return c, keyPath, nil
}

// EncryptString encrypts plaintext into "enc:v1:<base64(nonce||ciphertext)>".
// Empty values, already-encrypted strings, and ${ENV:...} references are left untouched.
func (c *SecretCipher) EncryptString(plaintext string) (string, error) {
	if c == nil || plaintext == "" || strings.HasPrefix(plaintext, SecretEncPrefix) || isEnvRef(plaintext) {
		return plaintext, nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return SecretEncPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptString decrypts an "enc:v1:..." string. Legacy plaintext values pass through unchanged.
func (c *SecretCipher) DecryptString(stored string) (string, error) {
	if !strings.HasPrefix(stored, SecretEncPrefix) {
		return stored, nil
	}
	if c == nil {
		return "", errors.New("configuration contains encrypted secrets (enc:v1:) but no master key is loaded")
	}
	payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, SecretEncPrefix))
	if err != nil {
		return "", fmt.Errorf("decode encrypted secret: %w", err)
	}
	ns := c.aead.NonceSize()
	if len(payload) < ns+c.aead.Overhead() {
		return "", errors.New("truncated encrypted secret")
	}
	plain, err := c.aead.Open(nil, payload[:ns], payload[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret (wrong master key or corrupted value): %w", err)
	}
	return string(plain), nil
}

func isEnvRef(v string) bool {
	trimmed := strings.TrimSpace(v)
	return strings.HasPrefix(trimmed, "${ENV:") && strings.HasSuffix(trimmed, "}")
}

// encryptRawSecrets recursively clones a JSON-like tree and encrypts string values under secret keys.
func encryptRawSecrets(c *SecretCipher, value any) (any, error) {
	if c == nil {
		return value, nil
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			if IsSecretKey(k) {
				if str, ok := v.(string); ok {
					enc, err := c.EncryptString(str)
					if err != nil {
						return nil, fmt.Errorf("encrypt %q: %w", k, err)
					}
					out[k] = enc
					continue
				}
			}
			child, err := encryptRawSecrets(c, v)
			if err != nil {
				return nil, err
			}
			out[k] = child
		}
		return out, nil
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			child, err := encryptRawSecrets(c, item)
			if err != nil {
				return nil, err
			}
			out[i] = child
		}
		return out, nil
	default:
		return value, nil
	}
}

// decryptRawSecrets recursively decrypts any "enc:v1:..." string values in a JSON-like tree.
func decryptRawSecrets(c *SecretCipher, value any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			child, err := decryptRawSecrets(c, v)
			if err != nil {
				return nil, err
			}
			out[k] = child
		}
		return out, nil
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			child, err := decryptRawSecrets(c, item)
			if err != nil {
				return nil, err
			}
			out[i] = child
		}
		return out, nil
	case string:
		if strings.HasPrefix(typed, SecretEncPrefix) {
			return c.DecryptString(typed)
		}
		return typed, nil
	default:
		return value, nil
	}
}
