/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509/pkix"
	"fmt"
	"testing"

	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/pki"
	"k8s.io/kops/upup/pkg/fi"
)

// fakeKeystore serves the keypair of the cluster CA, and no other keypair.
type fakeKeystore struct {
	certificate *pki.Certificate
	privateKey  *pki.PrivateKey
}

func (k *fakeKeystore) FindPrimaryKeypair(ctx context.Context, name string) (*pki.Certificate, *pki.PrivateKey, error) {
	if name != fi.CertificateIDCA {
		return nil, nil, fmt.Errorf("unknown CA %q", name)
	}
	return k.certificate, k.privateKey, nil
}

func TestDoCallbackChallenge(t *testing.T) {
	clusterName := "cluster.example.com"

	// The challenge server certificate has an RSA key, and so does the CA unless
	// a case sets another key. Pin the key size, so that a larger size from the
	// environment does not slow the test down.
	t.Setenv("KOPS_RSA_PRIVATE_KEY_SIZE", "2048")

	ecdsaCAKey, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatalf("error generating ECDSA CA key: %v", err)
	}

	grid := []struct {
		name string
		// caPrivateKey is the key of the cluster CA. If nil, the CA gets an RSA key.
		caPrivateKey *pki.PrivateKey
		// maxTLSVersion is the highest TLS version that the challenge server
		// accepts. If zero, the server keeps its own TLS settings.
		maxTLSVersion uint16
		// expectedTLSVersion is the TLS version that the handshake must negotiate.
		expectedTLSVersion uint16
	}{
		{
			name:               "RSA CA",
			expectedTLSVersion: tls.VersionTLS13,
		},
		{
			name:               "RSA CA with TLS 1.2",
			maxTLSVersion:      tls.VersionTLS12,
			expectedTLSVersion: tls.VersionTLS12,
		},
		{
			name:               "ECDSA CA",
			caPrivateKey:       &pki.PrivateKey{Key: ecdsaCAKey},
			expectedTLSVersion: tls.VersionTLS13,
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			ctx := t.Context()

			caCertificate, caPrivateKey, _, err := pki.IssueCert(ctx, &pki.IssueCertRequest{
				Type:       "ca",
				Subject:    pkix.Name{CommonName: "kubernetes-ca"},
				PrivateKey: g.caPrivateKey,
			}, nil)
			if err != nil {
				t.Fatalf("error creating CA: %v", err)
			}
			caBundle, err := caCertificate.AsBytes()
			if err != nil {
				t.Fatalf("error encoding CA: %v", err)
			}

			server, err := NewChallengeServer(clusterName, caBundle)
			if err != nil {
				t.Fatalf("error from NewChallengeServer: %v", err)
			}
			if g.maxTLSVersion != 0 {
				server.tlsConfig.MaxVersion = g.maxTLSVersion
			}

			// Capture the state of the TLS handshake on the challenge server, to
			// check the TLS version and the client certificate that it verified.
			connectionStates := make(chan tls.ConnectionState, 1)
			server.tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
				select {
				case connectionStates <- state:
				default:
				}
				return nil
			}
			listener, err := server.NewListener(ctx, "127.0.0.1:0")
			if err != nil {
				t.Fatalf("error from NewListener: %v", err)
			}
			defer listener.Stop()

			c, err := NewChallengeClient(&fakeKeystore{certificate: caCertificate, privateKey: caPrivateKey})
			if err != nil {
				t.Fatalf("error from NewChallengeClient: %v", err)
			}

			// The challenge server on a node must accept the ECDSA client
			// certificate that the cluster CA signed.
			bootstrapRequest := &nodeup.BootstrapRequest{Challenge: listener.CreateChallenge()}
			if err := c.DoCallbackChallenge(ctx, clusterName, listener.Endpoint(), bootstrapRequest); err != nil {
				t.Fatalf("error from DoCallbackChallenge: %v", err)
			}

			var connectionState tls.ConnectionState
			select {
			case connectionState = <-connectionStates:
			default:
				t.Fatalf("the challenge server did not complete a TLS handshake")
			}
			if connectionState.Version != g.expectedTLSVersion {
				t.Errorf("unexpected TLS version %v, expected %v", tls.VersionName(connectionState.Version), tls.VersionName(g.expectedTLSVersion))
			}
			if len(connectionState.PeerCertificates) == 0 {
				t.Fatalf("the challenge server did not receive a client certificate")
			}
			peerCertificate := connectionState.PeerCertificates[0]
			publicKey, ok := peerCertificate.PublicKey.(*ecdsa.PublicKey)
			if !ok {
				t.Fatalf("unexpected public key type %T, expected *ecdsa.PublicKey", peerCertificate.PublicKey)
			}
			if publicKey.Curve != elliptic.P384() {
				t.Errorf("unexpected curve %v, expected P-384", publicKey.Curve.Params().Name)
			}
		})
	}
}
