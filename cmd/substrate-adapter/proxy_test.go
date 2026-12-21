package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRouterCertificateReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "router.pem")
	roots := x509.NewCertPool()
	if _, err := routerTransport(roots, file); err == nil {
		t.Fatal("missing client identity accepted")
	}
	// Use the test server key pair to reproduce the single PEM file projected by Kubernetes.
	router := httptest.NewTLSServer(http.NotFoundHandler())
	defer router.Close()
	pair := router.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	data := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})...)
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	transport, err := routerTransport(roots, file)
	if err != nil {
		t.Fatal(err)
	}
	config := transport.TLSClientConfig
	if config.RootCAs != roots || config.InsecureSkipVerify || config.MinVersion != tls.VersionTLS13 || transport.Proxy != nil {
		t.Fatal("invalid router TLS transport")
	}
	if _, err = config.GetClientCertificate(nil); err != nil {
		t.Fatal(err)
	}
	// Simulate a broken rotation. The next handshake must fail instead of using stale credentials.
	if err = os.WriteFile(file, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = config.GetClientCertificate(nil); err == nil {
		t.Fatal("reused old client credentials")
	}
}
