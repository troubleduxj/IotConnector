package northbound

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mintTestCertChain(t *testing.T) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "FB Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	signLeaf := func(cn string, eku x509.ExtKeyUsage, ips []net.IP) ([]byte, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{eku},
			IPAddresses:  ips,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, _ := x509.MarshalECPrivateKey(key)
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER})
	}

	srvCertPEM, srvKeyPEM = signLeaf("mqtt-broker", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	cliCertPEM, cliKeyPEM = signLeaf("fb-edge-client", x509.ExtKeyUsageClientAuth, nil)
	return
}

func TestNorthboundBuildTLSConfigAndMTLSHandshake(t *testing.T) {
	caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM := mintTestCertChain(t)

	// 1. Plain tcp without TLS fields returns nil tls.Config.
	cfgPlain := ConfigFromRaw(map[string]any{"url": "mqtt://127.0.0.1:1883"})
	if tc, err := buildTLSConfig(cfgPlain, normalizeBrokerURL(cfgPlain.URL)); err != nil || tc != nil {
		t.Fatalf("expected nil tls.Config for plain mqtt, got %v err=%v", tc, err)
	}

	// 2. Partial clientCert without clientKey fails clearly.
	if _, err := buildTLSConfig(Config{ClientCert: string(cliCertPEM)}, "ssl://127.0.0.1:8883"); err == nil {
		t.Fatal("expected error when clientCert set without clientKey")
	}

	// 3. Inline PEM mTLS config performs real mutual TLS handshake with strict client cert verification.
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgMTLS := ConfigFromRaw(map[string]any{
		"url":        "mqtts://127.0.0.1:8883",
		"caCert":     caFile,             // file path mode
		"clientCert": string(cliCertPEM), // inline PEM mode
		"clientKey":  string(cliKeyPEM),  // inline PEM mode
	})
	clientTLS, err := buildTLSConfig(cfgMTLS, normalizeBrokerURL(cfgMTLS.URL))
	if err != nil || clientTLS == nil {
		t.Fatalf("buildTLSConfig mTLS failed: %v", err)
	}

	srvPair, err := tls.X509KeyPair(srvCertPEM, srvKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	clientCAPool := x509.NewCertPool()
	clientCAPool.AppendCertsFromPEM(caPEM)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{srvPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientCAPool,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	peerCN := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tc := conn.(*tls.Conn)
		if err := tc.Handshake(); err == nil && len(tc.ConnectionState().PeerCertificates) > 0 {
			peerCN <- tc.ConnectionState().PeerCertificates[0].Subject.CommonName
		}
	}()

	conn, err := tls.Dial("tcp", ln.Addr().String(), clientTLS)
	if err != nil {
		t.Fatalf("mTLS client dial failed: %v", err)
	}
	_ = conn.Close()

	select {
	case cn := <-peerCN:
		if cn != "fb-edge-client" {
			t.Fatalf("server saw peer CN=%q, want fb-edge-client", cn)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mTLS peer certificate verification")
	}
}
