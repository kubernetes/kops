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
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	kops "k8s.io/kops/pkg/apis/kops/v1alpha2"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/bootstrap/pkibootstrap"
	"k8s.io/kops/pkg/pki"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const testHostname = "vm1"

// hostClient serves a single Host object; the verifier only calls Get.
type hostClient struct {
	client.Client
	host *kops.Host
}

func (c *hostClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Namespace != c.host.Namespace || key.Name != c.host.Name {
		return fmt.Errorf("unexpected host %v", key)
	}
	c.host.DeepCopyInto(obj.(*kops.Host))
	return nil
}

func mustECDSA(t *testing.T, curve elliptic.Curve) crypto.Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatalf("generating ECDSA key: %v", err)
	}
	return k
}

func mustRSA(t *testing.T, bits int) crypto.Signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generating RSA key: %v", err)
	}
	return k
}

func mustMLDSA(t *testing.T, params mldsa.Parameters) crypto.Signer {
	t.Helper()
	k, err := mldsa.GenerateKey(params)
	if err != nil {
		t.Fatalf("generating ML-DSA key: %v", err)
	}
	return k
}

// privateKeyPEM encodes the key the way it is stored in /etc/kubernetes/kops/pki/machine/private.pem.
func privateKeyPEM(t *testing.T, key crypto.Signer) []byte {
	t.Helper()
	var block *pem.Block
	switch key := key.(type) {
	case *ecdsa.PrivateKey:
		b, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshalling ECDSA private key: %v", err)
		}
		block = &pem.Block{Type: "EC PRIVATE KEY", Bytes: b}
	case *rsa.PrivateKey:
		block = &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	default:
		b, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("marshalling private key: %v", err)
		}
		block = &pem.Block{Type: "PRIVATE KEY", Bytes: b}
	}
	return pem.EncodeToMemory(block)
}

// publicKeyPEM encodes the key the way it is stored in the Host object's spec.publicKey.
func publicKeyPEM(t *testing.T, key crypto.PublicKey) string {
	t.Helper()
	b, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatalf("marshalling public key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: b}))
}

// newVerifier builds a verifier for a cluster where the Host for testHostname has hostKey recorded.
func newVerifier(t *testing.T, hostKey crypto.PublicKey) bootstrap.Verifier {
	t.Helper()

	host := &kops.Host{}
	host.Namespace = "kops-system"
	host.Name = testHostname
	host.Spec.InstanceGroup = "nodes"
	host.Spec.PublicKey = publicKeyPEM(t, hostKey)

	v, err := NewVerifier(&pkibootstrap.Options{}, &hostClient{host: host})
	if err != nil {
		t.Fatalf("building verifier: %v", err)
	}
	return v
}

// encodeToken encodes a token the way it is sent in the Authorization header.
func encodeToken(t *testing.T, token *pkibootstrap.AuthToken) string {
	t.Helper()
	b, err := json.Marshal(token)
	if err != nil {
		t.Fatalf("marshalling token: %v", err)
	}
	return pkibootstrap.AuthenticationTokenPrefix + base64.StdEncoding.EncodeToString(b)
}

// signedToken builds a token with the given claims and a valid ECDSA signature by key,
// so that a rejection is caused by the claims and not by the signature.
func signedToken(t *testing.T, key crypto.Signer, data pkibootstrap.AuthTokenData) string {
	t.Helper()
	payload, err := json.Marshal(&data)
	if err != nil {
		t.Fatalf("marshalling token data: %v", err)
	}
	digest := sha256.Sum256(payload)
	signature, err := key.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		t.Fatalf("signing token data: %v", err)
	}
	return encodeToken(t, &pkibootstrap.AuthToken{Data: payload, Signature: signature})
}

// verifyWithKeys signs a bootstrap request with nodeKey, as nodeup does,
// and verifies it against a Host that has hostKey recorded, as kops-controller does.
func verifyWithKeys(t *testing.T, nodeKey crypto.Signer, hostKey crypto.PublicKey) error {
	t.Helper()

	parsed, err := pki.ParsePEMPrivateKey(privateKeyPEM(t, nodeKey))
	if err != nil {
		t.Fatalf("parsing private key: %v", err)
	}
	authenticator, err := pkibootstrap.NewAuthenticator(testHostname, parsed.Key)
	if err != nil {
		t.Fatalf("building authenticator: %v", err)
	}
	body := []byte(`{"apiVersion":"bootstrap.kops.k8s.io/v1alpha1"}`)
	token, err := authenticator.CreateToken(body)
	if err != nil {
		t.Fatalf("creating token: %v", err)
	}

	result, err := newVerifier(t, hostKey).VerifyToken(t.Context(), nil, token, body)
	if err != nil {
		return err
	}
	if result.NodeName != testHostname || result.InstanceGroupName != "nodes" {
		t.Errorf("unexpected result %+v", result)
	}
	return nil
}

func TestVerifyToken(t *testing.T) {
	grid := []struct {
		name     string
		key      func(t *testing.T) crypto.Signer
		accepted bool
	}{
		{name: "ecdsa-p224", key: func(t *testing.T) crypto.Signer { return mustECDSA(t, elliptic.P224()) }, accepted: false},
		{name: "ecdsa-p256", key: func(t *testing.T) crypto.Signer { return mustECDSA(t, elliptic.P256()) }, accepted: true},
		{name: "ecdsa-p384", key: func(t *testing.T) crypto.Signer { return mustECDSA(t, elliptic.P384()) }, accepted: true},
		{name: "ecdsa-p521", key: func(t *testing.T) crypto.Signer { return mustECDSA(t, elliptic.P521()) }, accepted: true},
		{name: "rsa-3072", key: func(t *testing.T) crypto.Signer { return mustRSA(t, 3072) }, accepted: false},
		{name: "mldsa-44", key: func(t *testing.T) crypto.Signer { return mustMLDSA(t, mldsa.MLDSA44()) }, accepted: true},
		{name: "mldsa-65", key: func(t *testing.T) crypto.Signer { return mustMLDSA(t, mldsa.MLDSA65()) }, accepted: true},
		{name: "mldsa-87", key: func(t *testing.T) crypto.Signer { return mustMLDSA(t, mldsa.MLDSA87()) }, accepted: true},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			key := g.key(t)

			err := verifyWithKeys(t, key, key.Public())
			if g.accepted && err != nil {
				t.Errorf("expected token to be accepted, got error: %v", err)
			}
			if !g.accepted && err == nil {
				t.Errorf("expected token to be rejected")
			}

			// A token signed by a key other than the one recorded for the host must never verify.
			if err := verifyWithKeys(t, g.key(t), key.Public()); err == nil {
				t.Errorf("expected token signed by a different key to be rejected")
			}
		})
	}
}

// TestVerifyTokenKeyTypeMismatch checks that a signature is only checked
// with the algorithm of the key recorded for the host.
func TestVerifyTokenKeyTypeMismatch(t *testing.T) {
	keys := []crypto.Signer{
		mustECDSA(t, elliptic.P384()),
		mustMLDSA(t, mldsa.MLDSA65()),
	}
	for i, nodeKey := range keys {
		for j, hostKey := range keys {
			if i == j {
				continue
			}
			if err := verifyWithKeys(t, nodeKey, hostKey.Public()); err == nil {
				t.Errorf("expected token signed by %T to be rejected for host key %T", nodeKey, hostKey.Public())
			}
		}
	}
}

// TestVerifyTokenClaims checks the claims of a correctly signed token: the timestamp,
// the audience, the hash of the request body and the name of the host.
func TestVerifyTokenClaims(t *testing.T) {
	key := mustECDSA(t, elliptic.P384())
	v := newVerifier(t, key.Public())

	body := []byte(`{"apiVersion":"bootstrap.kops.k8s.io/v1alpha1"}`)
	bodyHash := sha256.Sum256(body)

	grid := []struct {
		name    string
		mutate  func(data *pkibootstrap.AuthTokenData)
		body    []byte
		wantErr string
	}{
		{name: "valid", mutate: func(data *pkibootstrap.AuthTokenData) {}, body: body},
		{name: "timestamp within the allowed skew", mutate: func(data *pkibootstrap.AuthTokenData) { data.Timestamp -= 240 }, body: body},
		{name: "timestamp too old", mutate: func(data *pkibootstrap.AuthTokenData) { data.Timestamp -= 600 }, body: body, wantErr: "incorrect Timestamp"},
		{name: "timestamp in the future", mutate: func(data *pkibootstrap.AuthTokenData) { data.Timestamp += 600 }, body: body, wantErr: "incorrect Timestamp"},
		{name: "different audience", mutate: func(data *pkibootstrap.AuthTokenData) { data.Audience = "kops.k8s.io/other" }, body: body, wantErr: "incorrect Audience"},
		{name: "different request body", mutate: func(data *pkibootstrap.AuthTokenData) {}, body: []byte(`{}`), wantErr: "incorrect RequestHash"},
		{name: "host without a Host object", mutate: func(data *pkibootstrap.AuthTokenData) { data.Instance = "vm2" }, body: body, wantErr: "error getting host"},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			data := pkibootstrap.AuthTokenData{
				Instance:    testHostname,
				RequestHash: bodyHash[:],
				Timestamp:   time.Now().Unix(),
				Audience:    pkibootstrap.AudienceNodeAuthentication,
			}
			g.mutate(&data)

			_, err := v.VerifyToken(t.Context(), nil, signedToken(t, key, data), g.body)
			switch {
			case g.wantErr == "" && err != nil:
				t.Errorf("expected token to be accepted, got error: %v", err)
			case g.wantErr != "" && err == nil:
				t.Errorf("expected error containing %q, got none", g.wantErr)
			case g.wantErr != "" && !strings.Contains(err.Error(), g.wantErr):
				t.Errorf("expected error containing %q, got: %v", g.wantErr, err)
			}
		})
	}
}

// TestVerifyTokenMalformed checks that a token that cannot be decoded is rejected, and that only
// a token for another authentication scheme is passed on to the next verifier in the chain.
func TestVerifyTokenMalformed(t *testing.T) {
	key := mustECDSA(t, elliptic.P384())
	v := newVerifier(t, key.Public())
	body := []byte(`{"apiVersion":"bootstrap.kops.k8s.io/v1alpha1"}`)

	if _, err := v.VerifyToken(t.Context(), nil, "Bearer abc", body); !errors.Is(err, bootstrap.ErrNotThisVerifier) {
		t.Errorf("expected ErrNotThisVerifier for another authentication scheme, got: %v", err)
	}

	prefix := pkibootstrap.AuthenticationTokenPrefix
	for name, token := range map[string]string{
		"empty":             prefix,
		"not base64":        prefix + "!!!",
		"not JSON":          prefix + base64.StdEncoding.EncodeToString([]byte("not JSON")),
		"data is not JSON":  encodeToken(t, &pkibootstrap.AuthToken{Data: []byte("not JSON")}),
		"data is not there": encodeToken(t, &pkibootstrap.AuthToken{}),
	} {
		_, err := v.VerifyToken(t.Context(), nil, token, body)
		if err == nil {
			t.Errorf("expected %s token to be rejected", name)
		}
		if errors.Is(err, bootstrap.ErrNotThisVerifier) {
			t.Errorf("expected %s token to be rejected by this verifier, got: %v", name, err)
		}
	}
}

// TestVerifySignatureCorrupted checks that only the exact signature of the exact payload verifies.
func TestVerifySignatureCorrupted(t *testing.T) {
	payload := []byte(`{"instance":"vm1"}`)

	ecdsaKey := mustECDSA(t, elliptic.P384())
	digest := sha256.Sum256(payload)
	ecdsaSignature, err := ecdsaKey.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		t.Fatalf("signing with ECDSA key: %v", err)
	}

	mldsaKey := mustMLDSA(t, mldsa.MLDSA65())
	mldsaSignature, err := mldsaKey.Sign(rand.Reader, payload, &mldsa.Options{Context: pkibootstrap.AudienceNodeAuthentication})
	if err != nil {
		t.Fatalf("signing with ML-DSA key: %v", err)
	}
	// An ML-DSA signature with another context must not verify.
	otherContext, err := mldsaKey.Sign(rand.Reader, payload, crypto.Hash(0))
	if err != nil {
		t.Fatalf("signing with ML-DSA key: %v", err)
	}
	if verifySignature(mldsaKey.Public(), payload, otherContext) {
		t.Errorf("expected ML-DSA signature with an empty context to be rejected")
	}

	grid := []struct {
		name      string
		key       crypto.PublicKey
		signature []byte
	}{
		{name: "ecdsa", key: ecdsaKey.Public(), signature: ecdsaSignature},
		{name: "mldsa", key: mldsaKey.Public(), signature: mldsaSignature},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			if !verifySignature(g.key, payload, g.signature) {
				t.Fatalf("expected valid signature to verify")
			}

			flipped := bytes.Clone(g.signature)
			flipped[len(flipped)-1] ^= 0x01
			for name, signature := range map[string][]byte{
				"empty":     nil,
				"truncated": g.signature[:len(g.signature)-1],
				"flipped":   flipped,
			} {
				if verifySignature(g.key, payload, signature) {
					t.Errorf("expected %s signature to be rejected", name)
				}
			}

			if verifySignature(g.key, append(bytes.Clone(payload), ' '), g.signature) {
				t.Errorf("expected signature of a different payload to be rejected")
			}
		})
	}
}
