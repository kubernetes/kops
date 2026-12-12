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
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/pki"
	pb "k8s.io/kops/proto/kops/bootstrap/v1"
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

// expectP384Key fails the test unless the certificate has an ECDSA P-384 key.
func expectP384Key(t *testing.T, certificate *x509.Certificate) {
	t.Helper()
	publicKey, ok := certificate.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("unexpected public key type %T for %q, expected *ecdsa.PublicKey", certificate.PublicKey, certificate.Subject.CommonName)
	}
	if publicKey.Curve != elliptic.P384() {
		t.Errorf("unexpected curve %v for %q, expected P-384", publicKey.Curve.Params().Name, certificate.Subject.CommonName)
	}
}

// startTestChallengeServer starts a challenge server for the cluster. It returns the
// listener of the server, and a challenge client that holds the cluster CA.
func startTestChallengeServer(t *testing.T, clusterName string) (*ChallengeListener, *ChallengeClient) {
	t.Helper()
	ctx := t.Context()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatalf("error generating CA key: %v", err)
	}
	caCertificate, caPrivateKey, _, err := pki.IssueCert(ctx, &pki.IssueCertRequest{
		Type:       "ca",
		Subject:    pkix.Name{CommonName: "kubernetes-ca"},
		PrivateKey: &pki.PrivateKey{Key: caKey},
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
	listener, err := server.NewListener(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("error from NewListener: %v", err)
	}
	t.Cleanup(listener.Stop)

	c, err := NewChallengeClient(&fakeKeystore{certificate: caCertificate, privateKey: caPrivateKey})
	if err != nil {
		t.Fatalf("error from NewChallengeClient: %v", err)
	}
	return listener, c
}

// TestChallengeServerCertificate checks the certificate that a node sends in a
// challenge, which is the certificate that kops-controller trusts.
func TestChallengeServerCertificate(t *testing.T) {
	listener, _ := startTestChallengeServer(t, "cluster.example.com")

	certificate, err := pki.ParsePEMCertificate(listener.CreateChallenge().ServerCA)
	if err != nil {
		t.Fatalf("error parsing the challenge server certificate: %v", err)
	}
	expectP384Key(t, certificate.Certificate)
	if certificate.Certificate.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("unexpected key usage %v, expected only digital signature", certificate.Certificate.KeyUsage)
	}
}

// TestDoCallbackChallengeRejectsServer checks that kops-controller fails the challenge
// if the challenge server does not present the certificate that it expects.
func TestDoCallbackChallengeRejectsServer(t *testing.T) {
	clusterName := "cluster.example.com"

	grid := []struct {
		name string
		// challengeClusterName is the cluster that kops-controller runs the challenge for.
		challengeClusterName string
		// otherServerCertificate is true if the challenge carries the certificate
		// of another challenge server of the same cluster.
		otherServerCertificate bool
		// expectedError is a part of the error from the certificate verification.
		expectedError string
	}{
		{
			name:                   "certificate of another challenge server",
			challengeClusterName:   clusterName,
			otherServerCertificate: true,
			expectedError:          "x509: certificate signed by unknown authority",
		},
		{
			name:                 "challenge server of another cluster",
			challengeClusterName: "other.example.com",
			expectedError:        "x509: certificate is valid for challenge-server.cluster.example.com, not challenge-server.other.example.com",
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			listener, c := startTestChallengeServer(t, clusterName)

			challenge := listener.CreateChallenge()
			if g.otherServerCertificate {
				otherListener, _ := startTestChallengeServer(t, clusterName)
				challenge.ServerCA = otherListener.CreateChallenge().ServerCA
			}

			bootstrapRequest := &nodeup.BootstrapRequest{Challenge: challenge}
			err := c.DoCallbackChallenge(t.Context(), g.challengeClusterName, listener.Endpoint(), bootstrapRequest)
			if err == nil {
				t.Fatalf("expected an error from DoCallbackChallenge")
			}
			if !strings.Contains(err.Error(), g.expectedError) {
				t.Errorf("unexpected error %q, expected it to contain %q", err, g.expectedError)
			}
		})
	}
}

// TestChallengeWithRSAClientCertificate checks that the challenge server answers a
// kops-controller that presents a client certificate with an RSA key. During a kOps
// upgrade, a node can boot before the control plane is updated, and the kops-controller
// of an earlier kOps release issues its client certificate with an RSA key.
func TestChallengeWithRSAClientCertificate(t *testing.T) {
	ctx := t.Context()
	clusterName := "cluster.example.com"

	// Pin the size of the client certificate key, so that a larger size from the
	// environment does not slow the test down.
	t.Setenv("KOPS_RSA_PRIVATE_KEY_SIZE", "2048")

	listener, c := startTestChallengeServer(t, clusterName)
	challenge := listener.CreateChallenge()

	certificate, privateKey, _, err := pki.IssueCert(ctx, &pki.IssueCertRequest{
		Validity: 1 * time.Hour,
		Signer:   fi.CertificateIDCA,
		Type:     "client",
		Subject:  challengeKopsControllerSubject(clusterName),
	}, c.keystore)
	if err != nil {
		t.Fatalf("error creating client certificate: %v", err)
	}
	if _, ok := privateKey.Key.(*rsa.PrivateKey); !ok {
		t.Fatalf("unexpected client key type %T, expected *rsa.PrivateKey", privateKey.Key)
	}

	serverCAs := x509.NewCertPool()
	if !serverCAs.AppendCertsFromPEM(challenge.ServerCA) {
		t.Fatalf("error loading the challenge server certificate")
	}
	tlsConfig := &tls.Config{
		RootCAs: serverCAs,
		Certificates: []tls.Certificate{{
			PrivateKey:  privateKey.Key,
			Certificate: [][]byte{certificate.Certificate.Raw},
		}},
		ServerName: challengeServerHostName(clusterName),
	}
	conn, err := grpc.NewClient(listener.Endpoint(), grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		t.Fatalf("error creating client for %q: %v", listener.Endpoint(), err)
	}
	defer conn.Close()

	nonce := randomBytes(16)
	response, err := pb.NewCallbackServiceClient(conn).Challenge(ctx, &pb.ChallengeRequest{
		ChallengeId:     challenge.ChallengeID,
		ChallengeRandom: nonce,
	})
	if err != nil {
		t.Fatalf("error from callback challenge: %v", err)
	}
	if !bytes.Equal(response.GetChallengeResponse(), buildChallengeResponse(challenge.ChallengeSecret, nonce)) {
		t.Errorf("callback challenge returned wrong result")
	}
}

// buildRSAChallengeServerCertificate builds a self-signed challenge server certificate
// with an RSA key and the key encipherment usage, which is the certificate that the
// nodeup of an earlier kOps release presents.
func buildRSAChallengeServerCertificate(t *testing.T, clusterName string) *tls.Certificate {
	t.Helper()

	privateKey, err := rsa.GenerateKey(cryptorand.Reader, 2048)
	if err != nil {
		t.Fatalf("error generating server key: %v", err)
	}
	serverName := challengeServerHostName(clusterName)
	now := time.Now()
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: serverName},
		NotBefore:             now.Add(-15 * time.Minute),
		NotAfter:              now.Add(45 * time.Minute),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{serverName},
	}
	der, err := x509.CreateCertificate(cryptorand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("error creating server certificate: %v", err)
	}
	return &tls.Certificate{PrivateKey: privateKey, Certificate: [][]byte{der}}
}

func TestDoCallbackChallenge(t *testing.T) {
	clusterName := "cluster.example.com"

	// The CA has an RSA key unless a case sets another key. Pin the key size, so
	// that a larger size from the environment does not slow the test down.
	t.Setenv("KOPS_RSA_PRIVATE_KEY_SIZE", "2048")

	ecdsaCAKey, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatalf("error generating ECDSA CA key: %v", err)
	}

	grid := []struct {
		name string
		// caPrivateKey is the key of the cluster CA. If nil, the CA gets an RSA key.
		caPrivateKey *pki.PrivateKey
		// rsaServerCertificate is true if the challenge server presents a certificate
		// with an RSA key, as the nodeup of an earlier kOps release does.
		rsaServerCertificate bool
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
		{
			name:                 "RSA server certificate",
			rsaServerCertificate: true,
			expectedTLSVersion:   tls.VersionTLS13,
		},
		{
			name:                 "RSA server certificate with TLS 1.2",
			rsaServerCertificate: true,
			maxTLSVersion:        tls.VersionTLS12,
			expectedTLSVersion:   tls.VersionTLS12,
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
			if g.rsaServerCertificate {
				serverCertificate := buildRSAChallengeServerCertificate(t, clusterName)
				server.tlsConfig.Certificates = []tls.Certificate{*serverCertificate}
				server.servingCA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCertificate.Certificate[0]})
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

			// The challenge must succeed with an ECDSA key in the client certificate:
			// kops-controller verifies the self-signed server certificate, and the
			// challenge server verifies the client certificate that the cluster CA
			// signed.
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
			expectP384Key(t, connectionState.PeerCertificates[0])
		})
	}
}

type countingKeystore struct {
	caCert *pki.Certificate
	caKey  *pki.PrivateKey
	calls  atomic.Int64
}

func newTestCAKeystore(t *testing.T) *countingKeystore {
	t.Helper()
	caCert, caKey, _, err := pki.IssueCert(context.Background(), &pki.IssueCertRequest{
		Type:     "ca",
		Subject:  pkix.Name{CommonName: "test-ca"},
		Validity: 24 * time.Hour,
	}, nil)
	if err != nil {
		t.Fatalf("failed to issue test CA: %v", err)
	}
	return &countingKeystore{
		caCert: caCert,
		caKey:  caKey,
	}
}

func (k *countingKeystore) FindPrimaryKeypair(ctx context.Context, name string) (*pki.Certificate, *pki.PrivateKey, error) {
	k.calls.Add(1)
	return k.caCert, k.caKey, nil
}

func TestChallengeClientCertCachingAndRotation(t *testing.T) {
	ks := newTestCAKeystore(t)
	client, err := NewChallengeClient(ks)
	if err != nil {
		t.Fatalf("NewChallengeClient: %v", err)
	}

	now := time.Now()
	var mu sync.Mutex
	client.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	// Concurrent calls should coalesce via singleflight and reuse the cached cert.
	var wg sync.WaitGroup
	certs := make([]*tls.Certificate, 8)
	for i := range certs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c, err := client.getClientCertificate(context.Background(), "cluster.example.com")
			if err != nil {
				t.Errorf("getClientCertificate failed: %v", err)
				return
			}
			certs[idx] = c
		}(i)
	}
	wg.Wait()

	if got := ks.calls.Load(); got != 1 {
		t.Fatalf("expected FindPrimaryKeypair to be called once, got %d", got)
	}
	for i := 1; i < len(certs); i++ {
		if certs[i] != certs[0] {
			t.Fatalf("expected all concurrent callers to receive the same cached certificate")
		}
	}

	// Subsequent call well before rotation threshold reuses the cert.
	cert2, err := client.getClientCertificate(context.Background(), "cluster.example.com")
	if err != nil {
		t.Fatalf("second getClientCertificate: %v", err)
	}
	if cert2 != certs[0] {
		t.Fatal("expected cached certificate to be reused")
	}
	if got := ks.calls.Load(); got != 1 {
		t.Fatalf("expected FindPrimaryKeypair still called once, got %d", got)
	}

	// Advance time so remaining validity <= 30m (50% of 1h TTL); should rotate.
	mu.Lock()
	now = certs[0].Leaf.NotAfter.Add(-clientCertRotateBefore)
	mu.Unlock()

	cert3, err := client.getClientCertificate(context.Background(), "cluster.example.com")
	if err != nil {
		t.Fatalf("rotated getClientCertificate: %v", err)
	}
	if cert3 == certs[0] {
		t.Fatal("expected certificate to rotate when remaining validity <= 30m")
	}
	if got := ks.calls.Load(); got != 2 {
		t.Fatalf("expected FindPrimaryKeypair to be called twice after rotation, got %d", got)
	}
}

func TestBuildChallengeTLSConfigMinVersion(t *testing.T) {
	pool := x509.NewCertPool()
	cfg := buildChallengeTLSConfig("cluster.example.com", pool, &tls.Certificate{})
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("expected TLS MinVersion %x, got %x", tls.VersionTLS12, cfg.MinVersion)
	}
}

func TestBuildChallengeServerCertificateRandomSerial(t *testing.T) {
	cert1, err := BuildChallengeServerCertificate("cluster.example.com")
	if err != nil {
		t.Fatalf("BuildChallengeServerCertificate 1: %v", err)
	}
	cert2, err := BuildChallengeServerCertificate("cluster.example.com")
	if err != nil {
		t.Fatalf("BuildChallengeServerCertificate 2: %v", err)
	}
	if cert1.Leaf.SerialNumber.Sign() <= 0 {
		t.Fatalf("expected positive serial number, got %v", cert1.Leaf.SerialNumber)
	}
	if cert2.Leaf.SerialNumber.Sign() <= 0 {
		t.Fatalf("expected positive serial number, got %v", cert2.Leaf.SerialNumber)
	}
	if cert1.Leaf.SerialNumber.Cmp(cert2.Leaf.SerialNumber) == 0 {
		t.Fatalf("expected distinct random serial numbers, both were %v", cert1.Leaf.SerialNumber)
	}
}
