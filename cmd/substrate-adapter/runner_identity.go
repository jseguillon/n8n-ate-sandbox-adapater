// Authenticate the remote runner's projected ATE PodIdentity on the gRPC listener.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"regexp"
)

var runnerIdentity = regexp.MustCompile(`^spiffe://[a-z0-9][a-z0-9.-]*/ns/[a-z0-9][a-z0-9-]*/sa/[a-z0-9][a-z0-9.-]*$`)

func configureRunnerIdentity(config *tls.Config, trustPath, identity string) error {
	if trustPath == "" && identity == "" {
		return nil
	}
	if trustPath == "" || !runnerIdentity.MatchString(identity) {
		return errors.New("runner mTLS requires a client CA and a service account SPIFFE ID")
	}
	bundle, err := os.ReadFile(trustPath)
	if err != nil {
		return fmt.Errorf("read runner client CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		return errors.New("runner client CA contains no certificates")
	}
	config.ClientCAs = roots
	config.ClientAuth = tls.RequireAndVerifyClientCert
	config.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
			return errors.New("missing verified runner certificate")
		}
		identities := state.PeerCertificates[0].URIs
		if len(identities) != 1 || identities[0].String() != identity {
			return errors.New("unexpected runner SPIFFE identity")
		}
		return nil
	}
	return nil
}
