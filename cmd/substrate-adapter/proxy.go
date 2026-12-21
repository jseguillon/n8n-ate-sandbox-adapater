// Serve the daemon endpoint with the adapter certificate and use PodIdentity upstream.
package main

import (
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/substrateadapter"
	"google.golang.org/grpc"
)

func routerTransport(roots *x509.CertPool, bundle string) (*http.Transport, error) {
	// Read both credentials from the same projected bundle on each new mTLS handshake.
	load := func(_ *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		data, err := os.ReadFile(bundle)
		if err != nil {
			return nil, err
		}
		pair, err := tls.X509KeyPair(data, data)
		if err != nil {
			return nil, err
		}
		return &pair, nil
	}
	// Fail startup if the initial PodIdentity is missing or invalid.
	if _, err := load(nil); err != nil {
		return nil, fmt.Errorf("read router client identity: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13, GetClientCertificate: load}
	return transport, nil
}

func serve(server *grpc.Server, listener net.Listener, adapter *substrateadapter.Server, serverTLS *tls.Config, roots *x509.CertPool, bearerToken string) error {
	defer func() { _ = listener.Close() }()
	origin := os.Getenv("SUBSTRATE_DAEMON_PROXY_ORIGIN")
	if origin == "" {
		return server.Serve(listener)
	}
	key, err := proxySigningKey(bearerToken)
	if err != nil {
		return err
	}
	transport, err := routerTransport(roots, os.Getenv("SUBSTRATE_ROUTER_CLIENT_BUNDLE"))
	if err != nil {
		return err
	}
	defer transport.CloseIdleConnections()
	ttl := substrateadapter.DefaultSignatureTTL
	if value := os.Getenv("SUBSTRATE_DAEMON_PROXY_SIGNATURE_TTL"); value != "" {
		ttl, err = time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid proxy signature TTL: %w", err)
		}
	}
	handler, err := adapter.EnableDaemonProxy(origin, key, ttl, transport)
	if err != nil {
		return err
	}
	endpoint, err := url.Parse(origin)
	if err != nil {
		return err
	}
	proxyTLS, err := proxyTLSConfig(endpoint.Scheme, serverTLS, os.Getenv("SUBSTRATE_DAEMON_PROXY_TLS_CERT_FILE"), os.Getenv("SUBSTRATE_DAEMON_PROXY_TLS_KEY_FILE"))
	if err != nil {
		return err
	}
	proxyListener, err := net.Listen("tcp", ":"+endpoint.Port())
	if err != nil {
		return err
	}
	proxy := &http.Server{Handler: handler, TLSConfig: proxyTLS, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32768}
	// If either listener fails, stop both so gRPC cannot advertise an unreachable proxy.
	stopped := make(chan error, 2)
	go func() {
		if proxyTLS == nil {
			stopped <- proxy.Serve(proxyListener)
			return
		}
		stopped <- proxy.ServeTLS(proxyListener, "", "")
	}()
	go func() { stopped <- server.Serve(listener) }()
	err = <-stopped
	server.Stop()
	_ = proxy.Close()
	return err
}

// Only the daemon listener can use plaintext. The gRPC and router TLS settings stay independent.
func proxyTLSConfig(scheme string, serverTLS *tls.Config, certPath, keyPath string) (*tls.Config, error) {
	switch scheme {
	case "http":
		if certPath != "" || keyPath != "" {
			return nil, fmt.Errorf("cannot use a proxy certificate with HTTP")
		}
		return nil, nil
	case "https":
		if certPath == "" && keyPath == "" {
			// Share the serving key pair without the gRPC client authentication policy.
			return &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: serverTLS.GetCertificate}, nil
		}
		if certPath == "" || keyPath == "" {
			return nil, fmt.Errorf("set both proxy certificate and key paths")
		}
		return serverTLSConfig(certPath, keyPath)
	default:
		return nil, fmt.Errorf("unsupported proxy scheme")
	}
}

// Reject accidental reuse even when two different Secrets contain the same value.
func proxySigningKey(bearerToken string) (string, error) {
	key := os.Getenv("SUBSTRATE_DAEMON_PROXY_HMAC_KEY")
	if len(key) < 32 || strings.TrimSpace(key) != key || subtle.ConstantTimeCompare([]byte(key), []byte(bearerToken)) == 1 {
		return "", fmt.Errorf("set SUBSTRATE_DAEMON_PROXY_HMAC_KEY to an independent key of at least 32 bytes without surrounding whitespace")
	}
	return key, nil
}
