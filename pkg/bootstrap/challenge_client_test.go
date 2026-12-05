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
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"

	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/pki"
)

// fakeKeystore serves a single CA keypair.
type fakeKeystore struct {
	certificate *pki.Certificate
	privateKey  *pki.PrivateKey
}

func (k *fakeKeystore) FindPrimaryKeypair(ctx context.Context, name string) (*pki.Certificate, *pki.PrivateKey, error) {
	return k.certificate, k.privateKey, nil
}

func TestDoCallbackChallenge(t *testing.T) {
	ctx := t.Context()
	clusterName := "cluster.example.com"

	// The CA and the challenge server certificate have RSA keys. A fixed small
	// size keeps the test fast.
	t.Setenv("KOPS_RSA_PRIVATE_KEY_SIZE", "2048")

	caCertificate, caPrivateKey, _, err := pki.IssueCert(ctx, &pki.IssueCertRequest{
		Type:    "ca",
		Subject: pkix.Name{CommonName: "kubernetes-ca"},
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

	// Capture the client certificate that the challenge server verified in the
	// TLS handshake, to check the key that kops-controller presented.
	peerCertificates := make(chan *x509.Certificate, 1)
	server.tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
		select {
		case peerCertificates <- state.PeerCertificates[0]:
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

	// The challenge server on a node must accept the ECDSA client certificate
	// that the RSA cluster CA signed.
	bootstrapRequest := &nodeup.BootstrapRequest{Challenge: listener.CreateChallenge()}
	if err := c.DoCallbackChallenge(ctx, clusterName, listener.Endpoint(), bootstrapRequest); err != nil {
		t.Fatalf("error from DoCallbackChallenge: %v", err)
	}

	peerCertificate := <-peerCertificates
	publicKey, ok := peerCertificate.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("unexpected public key type %T, expected *ecdsa.PublicKey", peerCertificate.PublicKey)
	}
	if publicKey.Curve != elliptic.P384() {
		t.Errorf("unexpected curve %v, expected P-384", publicKey.Curve.Params().Name)
	}
}
