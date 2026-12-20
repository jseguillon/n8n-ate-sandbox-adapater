package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestServerTLSRotation(t *testing.T) {
	directory := t.TempDir()
	bundle := filepath.Join(directory, "bundle.pem")
	if _, err := serverTLSConfig(bundle, bundle); err == nil {
		t.Fatal("missing certificate accepted")
	}
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	pair := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(bundle, append(private, public...))
	config, err := serverTLSConfig(bundle, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if config.MinVersion != tls.VersionTLS13 {
		t.Fatal("expected TLS 1.3")
	}
	write(bundle, []byte("invalid"))
	if _, err := config.GetCertificate(nil); err == nil {
		t.Fatal("served stale certificate")
	}
	write(bundle, append(public, private...))
	current, err := config.GetCertificate(nil)
	if err != nil || !bytes.Equal(current.Certificate[0], pair.Certificate[0]) {
		t.Fatal("failed to reload projected certificate")
	}
	certPath, keyPath := filepath.Join(directory, "tls.crt"), filepath.Join(directory, "tls.key")
	write(certPath, public)
	write(keyPath, private)
	if _, err := serverTLSConfig(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
}
