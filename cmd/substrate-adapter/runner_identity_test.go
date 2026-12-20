package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testRunnerID = "spiffe://cluster.local/ns/sandbox-system/sa/substrate-remote-runner"

func issueIdentity(t *testing.T, issuer *x509.Certificate, signer ed25519.PrivateKey, names ...string) tls.Certificate {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	for _, name := range names {
		identity, err := url.Parse(name)
		if err != nil {
			t.Fatal(err)
		}
		certificate.URIs = append(certificate.URIs, identity)
	}
	if issuer == nil {
		certificate.SerialNumber = big.NewInt(1)
		certificate.BasicConstraintsValid = true
		certificate.IsCA = true
		certificate.KeyUsage |= x509.KeyUsageCertSign
		issuer, signer = certificate, private
	}
	raw, err := x509.CreateCertificate(rand.Reader, certificate, issuer, public, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: private, Leaf: leaf}
}

func TestRunnerIdentity(t *testing.T) {
	issuer := issueIdentity(t, nil, nil)
	signer := issuer.PrivateKey.(ed25519.PrivateKey)
	trustPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(trustPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuer.Leaf.Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, id string }{
		{"", testRunnerID}, {trustPath, ""}, {trustPath, "spiffe://cluster.local/ns/ns/sa/*"}, {trustPath + ".missing", testRunnerID},
	} {
		if configureRunnerIdentity(&tls.Config{}, test.path, test.id) == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	config := &tls.Config{MinVersion: tls.VersionTLS13}
	if err := configureRunnerIdentity(config, "", ""); err != nil || config.ClientAuth != tls.NoClientCert {
		t.Fatal("unexpected client requirement")
	}
	if err := configureRunnerIdentity(config, trustPath, testRunnerID); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) { writer.WriteHeader(http.StatusNoContent) }))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = config
	server.StartTLS()
	defer server.Close()
	wrongID := "spiffe://cluster.local/ns/other/sa/substrate-remote-runner"
	other := issueIdentity(t, nil, nil)
	for _, test := range []struct {
		name    string
		certs   []tls.Certificate
		allowed bool
	}{
		{"expected runner", []tls.Certificate{issueIdentity(t, issuer.Leaf, signer, testRunnerID)}, true},
		{"no certificate", nil, false},
		{"different namespace", []tls.Certificate{issueIdentity(t, issuer.Leaf, signer, wrongID)}, false},
		{"ambiguous identity", []tls.Certificate{issueIdentity(t, issuer.Leaf, signer, testRunnerID, wrongID)}, false},
		{"no URI", []tls.Certificate{issueIdentity(t, issuer.Leaf, signer)}, false},
		{"untrusted CA", []tls.Certificate{issueIdentity(t, other.Leaf, other.PrivateKey.(ed25519.PrivateKey), testRunnerID)}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := server.Client().Transport.(*http.Transport).Clone()
			defer transport.CloseIdleConnections()
			transport.TLSClientConfig.Certificates = test.certs
			client := http.Client{Transport: transport, Timeout: 3 * time.Second}
			response, err := client.Get(server.URL)
			if response != nil {
				if closeErr := response.Body.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}
			if (err == nil) != test.allowed {
				t.Fatalf("expected accepted=%t, got error %v", test.allowed, err)
			}
		})
	}
}
