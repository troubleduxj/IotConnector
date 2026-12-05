package acquisition

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/go-sql-driver/mysql"
)

var (
	mysqlTLSMu         sync.Mutex
	registeredMySQLTLS = map[string]bool{}
)

// buildRDBTLSConfig 构造关系库 TLS 客户端配置，支持系统 CA、自定义 PEM CA 根证书与 SNI/ServerName 校验。
func buildRDBTLSConfig(sslMode, caPath, serverName string) (*tls.Config, error) {
	mode := strings.ToLower(strings.TrimSpace(sslMode))
	if mode == "" || mode == "disable" {
		return nil, nil
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if mode == "skip-verify" {
		cfg.InsecureSkipVerify = true
		return cfg, nil
	}
	if sni := strings.TrimSpace(serverName); sni != "" {
		cfg.ServerName = sni
	}
	if path := strings.TrimSpace(caPath); path != "" {
		pemBytes, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取 TLS CA 证书失败 (%s): %w", path, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("无效的 PEM CA 证书文件: %s", path)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// registerMySQLCustomTLS 注册带自定义 CA / ServerName 的 MySQL TLS 配置并返回注册名。
func registerMySQLCustomTLS(sslMode, caPath, serverName string) (string, error) {
	tlsCfg, err := buildRDBTLSConfig(sslMode, caPath, serverName)
	if err != nil {
		return "", err
	}
	if tlsCfg == nil {
		return "", nil
	}
	var caContent []byte
	if path := strings.TrimSpace(caPath); path != "" {
		caContent, _ = os.ReadFile(path)
	}
	h := sha256.New()
	h.Write([]byte(strings.ToLower(strings.TrimSpace(sslMode))))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(serverName)))
	h.Write([]byte{0})
	h.Write(caContent)
	name := "rdb-tls-" + hex.EncodeToString(h.Sum(nil))[:16]

	mysqlTLSMu.Lock()
	defer mysqlTLSMu.Unlock()
	if !registeredMySQLTLS[name] {
		if err := mysql.RegisterTLSConfig(name, tlsCfg); err != nil {
			return "", fmt.Errorf("注册 MySQL TLS 配置失败: %w", err)
		}
		registeredMySQLTLS[name] = true
	}
	return name, nil
}
