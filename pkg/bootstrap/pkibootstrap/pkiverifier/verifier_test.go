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

package pkiverifier

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kops "k8s.io/kops/pkg/apis/kops/v1alpha2"
	"k8s.io/kops/pkg/bootstrap/pkibootstrap"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type fakeHostClient struct {
	client.Client
	hosts map[client.ObjectKey]*kops.Host
}

func (f *fakeHostClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	h, ok := f.hosts[key]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Group: "kops.k8s.io", Resource: "hosts"}, key.Name)
	}
	*obj.(*kops.Host) = *h
	return nil
}

func buildTestPKIToken(t *testing.T, privKey *ecdsa.PrivateKey, data pkibootstrap.AuthTokenData) string {
	t.Helper()
	dataBytes, err := json.Marshal(&data)
	if err != nil {
		t.Fatalf("marshal token data: %v", err)
	}
	hash := sha256.Sum256(dataBytes)
	sig, err := ecdsa.SignASN1(rand.Reader, privKey, hash[:])
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	tokBytes, err := json.Marshal(&pkibootstrap.AuthToken{
		Data:      dataBytes,
		Signature: sig,
	})
	if err != nil {
		t.Fatalf("marshal token: %v", err)
	}
	return pkibootstrap.AuthenticationTokenPrefix + base64.StdEncoding.EncodeToString(tokBytes)
}

func newTestPKIVerifier(t *testing.T) (*verifier, *ecdsa.PrivateKey) {
	t.Helper()
	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	if err != nil {
		t.Fatalf("marshal pubkey: %v", err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})

	host := &kops.Host{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kops-system",
			Name:      "node-1",
		},
		Spec: kops.HostSpec{
			PublicKey:     string(pubPEM),
			InstanceGroup: "nodes",
		},
	}
	c := &fakeHostClient{
		hosts: map[client.ObjectKey]*kops.Host{
			{Namespace: "kops-system", Name: "node-1"}: host,
		},
	}
	v, err := NewVerifier(&pkibootstrap.Options{MaxTimeSkew: 300}, c)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return v.(*verifier), privKey
}

func TestPKIVerifierValidAndReplay(t *testing.T) {
	v, privKey := newTestPKIVerifier(t)
	body := []byte("bootstrap-request")
	reqHash := sha256.Sum256(body)
	data := pkibootstrap.AuthTokenData{
		Instance:    "node-1",
		RequestHash: reqHash[:],
		Timestamp:   time.Now().Unix(),
		Audience:    pkibootstrap.AudienceNodeAuthentication,
	}

	// Wrong signature must fail and must NOT poison the replay cache.
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate other key: %v", err)
	}
	badToken := buildTestPKIToken(t, otherKey, data)
	if _, err := v.VerifyToken(context.Background(), &http.Request{}, badToken, body); err == nil {
		t.Fatal("expected error for wrong signature")
	}

	// Valid token succeeds and emits a non-empty ReplayKey for server-side replay tracking.
	validToken := buildTestPKIToken(t, privKey, data)
	res, err := v.VerifyToken(context.Background(), &http.Request{}, validToken, body)
	if err != nil {
		t.Fatalf("unexpected error for valid token: %v", err)
	}
	if res.NodeName != "node-1" || res.InstanceGroupName != "nodes" {
		t.Fatalf("unexpected VerifyResult: %+v", res)
	}
	if res.ReplayKey == "" {
		t.Fatalf("expected non-empty ReplayKey on verified PKI token")
	}

	// A second freshly signed token yields a distinct ReplayKey.
	validToken2 := buildTestPKIToken(t, privKey, data)
	res2, err := v.VerifyToken(context.Background(), &http.Request{}, validToken2, body)
	if err != nil {
		t.Fatalf("unexpected error for second valid token: %v", err)
	}
	if res2.ReplayKey == "" || res2.ReplayKey == res.ReplayKey {
		t.Fatalf("expected distinct non-empty ReplayKey, got %q vs %q", res2.ReplayKey, res.ReplayKey)
	}
}

func TestPKIVerifierExpiredAndWrongAudience(t *testing.T) {
	v, privKey := newTestPKIVerifier(t)
	body := []byte("bootstrap-request")
	reqHash := sha256.Sum256(body)

	expiredToken := buildTestPKIToken(t, privKey, pkibootstrap.AuthTokenData{
		Instance:    "node-1",
		RequestHash: reqHash[:],
		Timestamp:   time.Now().Add(-10 * time.Minute).Unix(),
		Audience:    pkibootstrap.AudienceNodeAuthentication,
	})
	if _, err := v.VerifyToken(context.Background(), &http.Request{}, expiredToken, body); err == nil {
		t.Fatal("expected error for expired timestamp")
	}

	wrongAudToken := buildTestPKIToken(t, privKey, pkibootstrap.AuthTokenData{
		Instance:    "node-1",
		RequestHash: reqHash[:],
		Timestamp:   time.Now().Unix(),
		Audience:    "wrong-audience",
	})
	if _, err := v.VerifyToken(context.Background(), &http.Request{}, wrongAudToken, body); err == nil {
		t.Fatal("expected error for wrong audience")
	}
}
