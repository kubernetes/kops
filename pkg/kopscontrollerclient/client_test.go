/*
Copyright The Kubernetes Authors.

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

package kopscontrollerclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/pki"
	"k8s.io/kops/upup/pkg/fi"
)

const testClusterName = "minimal.example.com"

type fakeAuthenticator struct{}

func (fakeAuthenticator) CreateToken([]byte) (string, error) {
	return "fake-token", nil
}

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

func startTestChallengeServer(t *testing.T) (*bootstrap.ChallengeListener, *bootstrap.ChallengeClient) {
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

	server, err := bootstrap.NewChallengeServer(testClusterName, caBundle)
	if err != nil {
		t.Fatalf("error from NewChallengeServer: %v", err)
	}
	listener, err := server.NewListener(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("error from NewListener: %v", err)
	}
	t.Cleanup(listener.Stop)

	challengeClient, err := bootstrap.NewChallengeClient(&fakeKeystore{certificate: caCertificate, privateKey: caPrivateKey})
	if err != nil {
		t.Fatalf("error from NewChallengeClient: %v", err)
	}
	return listener, challengeClient
}

type bootstrapAttempt struct {
	challengeID  string
	challengeErr error
}

// fakeKopsController runs the callback challenge and drops the first connection after it.
type fakeKopsController struct {
	challengeClient   *bootstrap.ChallengeClient
	challengeEndpoint string

	mutex    sync.Mutex
	attempts []bootstrapAttempt
}

func (s *fakeKopsController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := &nodeup.BootstrapRequest{}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil || req.Challenge == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	err := s.challengeClient.DoCallbackChallenge(r.Context(), testClusterName, s.challengeEndpoint, req)

	s.mutex.Lock()
	first := len(s.attempts) == 0
	s.attempts = append(s.attempts, bootstrapAttempt{challengeID: req.Challenge.ChallengeID, challengeErr: err})
	s.mutex.Unlock()

	// Query retries transport errors only, so the first request fails without a response.
	if first {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, _ = w.Write([]byte("{}"))
}

func (s *fakeKopsController) getAttempts() []bootstrapAttempt {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]bootstrapAttempt(nil), s.attempts...)
}

func TestQuerySendsNewChallengeOnRetry(t *testing.T) {
	ctx := t.Context()

	listener, challengeClient := startTestChallengeServer(t)
	kopsController := &fakeKopsController{
		challengeClient:   challengeClient,
		challengeEndpoint: listener.Endpoint(),
	}
	server := httptest.NewTLSServer(kopsController)
	defer server.Close()

	baseURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("error parsing %q: %v", server.URL, err)
	}
	cas := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client := New(fakeAuthenticator{}, cas, *baseURL)
	defer client.Close()
	client.Backoff = wait.Backoff{Duration: 10 * time.Millisecond, Factor: 1, Steps: 4}

	request := &nodeup.BootstrapRequest{}
	var response nodeup.BootstrapResponse
	if err := client.Query(ctx, listener, request, &response); err != nil {
		t.Errorf("Query failed: %v", err)
	}
	if request.Challenge != nil {
		t.Errorf("Query changed the request of its caller")
	}

	attempts := kopsController.getAttempts()
	if len(attempts) != 2 {
		t.Fatalf("kops-controller got %d requests, expected 2", len(attempts))
	}
	if attempts[0].challengeErr != nil {
		t.Errorf("first request: challenge failed: %v", attempts[0].challengeErr)
	}
	if attempts[1].challengeID == attempts[0].challengeID {
		t.Errorf("second request reused challenge %q", attempts[0].challengeID)
	}
}
