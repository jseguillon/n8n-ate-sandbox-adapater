// Command substrate-adapter manages Agent Substrate workspaces for one remote runner.
package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/substrateadapter"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type tokenFile string

func (token tokenFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	raw, err := os.ReadFile(string(token))
	if err != nil {
		return nil, err
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return nil, errors.New("empty ATE token projection")
	}
	return map[string]string{"authorization": "Bearer " + value}, nil
}

func (tokenFile) RequireTransportSecurity() bool { return true }

func main() {
	if err := run(); err != nil {
		slog.Error("substrate adapter stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	token := os.Getenv("SUBSTRATE_ADAPTER_TOKEN")
	if len(token) < 32 || strings.TrimSpace(token) != token {
		return errors.New("set an adapter bearer token of at least 32 characters")
	}
	expected := "Bearer " + token
	capacity, err := strconv.ParseInt(os.Getenv("SUBSTRATE_ADAPTER_CAPACITY"), 10, 32)
	if err != nil || capacity < 1 {
		return errors.New("set SUBSTRATE_ADAPTER_CAPACITY to a positive integer")
	}
	address := os.Getenv("SUBSTRATE_API_ENDPOINT")
	if _, _, err = net.SplitHostPort(address); err != nil {
		return errors.New("set SUBSTRATE_API_ENDPOINT to host:port")
	}
	raw, err := os.ReadFile(os.Getenv("SUBSTRATE_CA_FILE"))
	if err != nil {
		return fmt.Errorf("read ATE CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return errors.New("invalid ATE CA")
	}
	tokenPath := os.Getenv("SUBSTRATE_TOKEN_FILE")
	if tokenPath == "" {
		return errors.New("set SUBSTRATE_TOKEN_FILE")
	}
	controlConn, err := grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})), grpc.WithPerRPCCredentials(tokenFile(tokenPath)))
	if err != nil {
		return err
	}
	defer func() {
		if err := controlConn.Close(); err != nil {
			slog.Warn("Closing ATE connection failed", "error", err)
		}
	}()
	adapter, err := substrateadapter.New(ate.NewControlClient(controlConn), os.Getenv("SUBSTRATE_ATESPACE"), os.Getenv("SUBSTRATE_ACTOR_TEMPLATE"), os.Getenv("SUBSTRATE_ADAPTER_RUNNER_ID"), os.Getenv("SUBSTRATE_ROUTER_ORIGIN"), int32(capacity))
	if err != nil {
		return err
	}
	if hosts, ok := os.LookupEnv("SUBSTRATE_ADAPTER_PUBLIC_HOSTS"); ok {
		if err := adapter.SetPublicHosts(hosts); err != nil {
			return err
		}
	}
	if os.Getenv("SUBSTRATE_ADAPTER_AGENT_FORKS") == "true" {
		if err := adapter.EnableAgentForks(os.Getenv("N8N_SANDBOX_SERVICE_URL"), os.Getenv("N8N_SANDBOX_SERVICE_API_KEY")); err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go adapter.ReconcileForks(ctx)
	}
	if previous := os.Getenv("SUBSTRATE_PREVIOUS_ACTOR_TEMPLATE"); previous != "" {
		if err := adapter.MigrateTemplate(previous); err != nil {
			return err
		}
	}
	slog.Warn("The experimental remote runtime uses an ActorTemplate with port 80 and NET_BIND_SERVICE")
	serverTLS, err := serverTLSConfig(os.Getenv("SUBSTRATE_ADAPTER_TLS_CERT_FILE"), os.Getenv("SUBSTRATE_ADAPTER_TLS_KEY_FILE"))
	if err != nil {
		return err
	}
	authenticate := func(ctx context.Context, request any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), []byte(expected)) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid adapter bearer token")
		}
		return next(ctx, request)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(serverTLS)), grpc.UnaryInterceptor(authenticate), grpc.StreamInterceptor(func(_ any, _ grpc.ServerStream, _ *grpc.StreamServerInfo, _ grpc.StreamHandler) error {
		return status.Error(codes.Unimplemented, "volume uploads are unsupported")
	}))
	pb.RegisterRemoteRuntimeServer(server, adapter)
	listenAddress := os.Getenv("SUBSTRATE_ADAPTER_LISTEN_ADDR")
	if listenAddress == "" {
		listenAddress = ":9443"
	}
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return err
	}
	return server.Serve(listener)
}

// Kubernetes replaces the projected bundle while the adapter is running.
// Read it once per handshake so the key and certificate always come from the same version.
func serverTLSConfig(certPath, keyPath string) (*tls.Config, error) {
	load := func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if certPath == keyPath {
			bundle, err := os.ReadFile(certPath)
			if err != nil {
				return nil, err
			}
			certificate, err := tls.X509KeyPair(bundle, bundle)
			return &certificate, err
		}
		certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
		return &certificate, err
	}
	if _, err := load(nil); err != nil {
		return nil, fmt.Errorf("load adapter server TLS key pair: %w", err)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: load}, nil
}
