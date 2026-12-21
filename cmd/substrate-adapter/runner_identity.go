// Authenticate the remote runner's client certificate on the gRPC listener.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"regexp"
)

var runnerIdentity = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

func configureRunnerIdentity(config *tls.Config, trustPath, identity string) error {
	if trustPath == "" && identity == "" {
		return nil
	}
	if trustPath == "" || len(identity) > 253 || !runnerIdentity.MatchString(identity) {
		return errors.New("runner mTLS requires a client CA and an exact runner DNS name")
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
		// Require one literal DNS SAN. Hostname matching would also allow wildcards.
		identities := state.PeerCertificates[0].DNSNames
		if len(identities) != 1 || identities[0] != identity {
			return errors.New("unexpected runner DNS identity")
		}
		return nil
	}
	return nil
}
