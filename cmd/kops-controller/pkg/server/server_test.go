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

package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/kops/cmd/kops-controller/pkg/config"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/vfs"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type fakeNodeClient struct {
	client.Client
	nodes map[string]*corev1.Node
}

func (f *fakeNodeClient) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	node, ok := f.nodes[key.Name]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "nodes"}, key.Name)
	}
	node.DeepCopyInto(obj.(*corev1.Node))
	return nil
}

type stubVerifier struct {
	fn func(ctx context.Context, r *http.Request, token string, body []byte) (*bootstrap.VerifyResult, error)
}

func (s *stubVerifier) VerifyToken(ctx context.Context, r *http.Request, token string, body []byte) (*bootstrap.VerifyResult, error) {
	return s.fn(ctx, r, token, body)
}

func writeTestCAFiles(t *testing.T, dir string, keypairID string, notAfter time.Time) {
	t.Helper()
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              notAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("creating CA cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(caKey)})

	if err := os.WriteFile(filepath.Join(dir, fi.CertificateIDCA+".crt"), certPEM, 0o600); err != nil {
		t.Fatalf("writing CA cert: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fi.CertificateIDCA+".key"), keyPEM, 0o600); err != nil {
		t.Fatalf("writing CA key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keypair-ids.yaml"), []byte(fmt.Sprintf("%s: %q\n", fi.CertificateIDCA, keypairID)), 0o600); err != nil {
		t.Fatalf("writing keypair-ids.yaml: %v", err)
	}
}

func newTestServer(t *testing.T, v bootstrap.Verifier, kubeClient client.Client, mutateOpt func(*config.Options)) (*Server, *vfs.VFSContext, string) {
	t.Helper()
	caDir := t.TempDir()
	writeTestCAFiles(t, caDir, "kp-1", time.Now().Add(24*time.Hour))

	vfsContext := vfs.NewVFSContext()
	vfsContext.ResetMemfsContext(true)
	memfsPath := "memfs://test-cluster"
	p, err := vfsContext.BuildVfsPath(memfsPath + "/igconfig/node/nodes/nodeupconfig.yaml")
	if err != nil {
		t.Fatalf("building vfs path: %v", err)
	}
	if err := p.WriteFile(context.Background(), bytes.NewReader([]byte("clusterName: test.example.com\n")), nil); err != nil {
		t.Fatalf("writing nodeupconfig: %v", err)
	}
	opt := &config.Options{
		ClusterName: "test.example.com",
		Cloud:       "metal",
		ConfigBase:  memfsPath,
		SecretStore: memfsPath + "/secrets",
		Server: &config.ServerOptions{
			Listen:                  "127.0.0.1:0",
			CABasePath:              caDir,
			SigningCAs:              []string{fi.CertificateIDCA},
			CertNames:               []string{"kubelet", "kubelet-server", "kube-proxy"},
			PerIPBootstrapQPS:       100,
			PerIPBootstrapBurst:     100,
			MaxConcurrentBootstraps: 16,
			ShutdownDrainSeconds:    -1,
		},
	}
	if mutateOpt != nil {
		mutateOpt(opt)
	}

	if kubeClient == nil {
		kubeClient = &fakeNodeClient{nodes: map[string]*corev1.Node{}}
	}

	srv, err := NewServer(vfsContext, opt, v, kubeClient)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, vfsContext, caDir
}

func generateRSAPubKeyPEM(t *testing.T, bits int) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generating %d-bit RSA key: %v", bits, err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshaling public key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: der}))
}

func generateECDSACSRPEM(t *testing.T, corruptSig bool) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating ECDSA key: %v", err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "ignored-by-server"},
	}, key)
	if err != nil {
		t.Fatalf("creating CSR: %v", err)
	}
	if corruptSig {
		csrDER[len(csrDER)-1] ^= 0xff
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))
}

func TestBootstrapMethodAndBodyLimit(t *testing.T) {
	srv, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			t.Fatal("verifier should not be called on rejected method/oversized body")
			return nil, nil
		},
	}, nil, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/bootstrap", nil)
	srv.bootstrap(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatalf("expected X-Request-Id header")
	}

	rec = httptest.NewRecorder()
	oversized := bytes.NewReader(bytes.Repeat([]byte("a"), maxBootstrapBodyBytes+128))
	req = httptest.NewRequest(http.MethodPost, "/bootstrap", oversized)
	srv.bootstrap(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", rec.Code)
	}
}

func TestBootstrapRateLimitAndDAGORShedding(t *testing.T) {
	gateBlock := make(chan struct{})
	srv, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			<-gateBlock
			return nil, fmt.Errorf("blocked")
		},
	}, nil, func(o *config.Options) {
		o.Server.MaxConcurrentBootstraps = 1
		o.Server.MaxBootstrapQueueWaitMs = 30
		o.Server.PerIPBootstrapQPS = 100
		o.Server.PerIPBootstrapBurst = 100
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}"))
		req.RemoteAddr = "10.0.0.1:1234"
		srv.bootstrap(rec, req)
	}()

	time.Sleep(15 * time.Millisecond)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}"))
	req.RemoteAddr = "10.0.0.2:1234"
	srv.bootstrap(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 from DAGOR gate, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429")
	}

	close(gateBlock)
	wg.Wait()

	srv2, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			return nil, fmt.Errorf("denied")
		},
	}, nil, func(o *config.Options) {
		o.Server.PerIPBootstrapQPS = 0.001
		o.Server.PerIPBootstrapBurst = 1
	})
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}"))
	req1.RemoteAddr = "10.1.1.1:5000"
	srv2.bootstrap(rec1, req1)
	if rec1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on first request, got %d", rec1.Code)
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}"))
	req2.RemoteAddr = "10.1.1.1:5001"
	srv2.bootstrap(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on second request from same IP, got %d", rec2.Code)
	}
}

func TestBootstrapSecurityNegativeCases(t *testing.T) {
	existingBootstrappedNotReady := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "node-notready-bootstrapped",
			Annotations: map[string]string{
				BootstrappedNodeAnnotation: "true",
			},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionFalse},
			},
		},
	}
	kubeClient := &fakeNodeClient{
		nodes: map[string]*corev1.Node{
			existingBootstrappedNotReady.Name: existingBootstrappedNotReady,
		},
	}

	t.Run("wrapped ErrAlreadyExists returns 409", func(t *testing.T) {
		srv, _, _ := newTestServer(t, &stubVerifier{
			fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
				return nil, fmt.Errorf("wrapped: %w", bootstrap.ErrAlreadyExists)
			},
		}, kubeClient, nil)
		rec := httptest.NewRecorder()
		srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}")))
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d", rec.Code)
		}
	})

	t.Run("missing InstanceGroupName and CAPIMachine denied even without IncludeNodeConfig", func(t *testing.T) {
		srv, _, _ := newTestServer(t, &stubVerifier{
			fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
				return &bootstrap.VerifyResult{NodeName: "foreign-vm"}, nil
			},
		}, kubeClient, nil)
		body, _ := json.Marshal(nodeup.BootstrapRequest{
			APIVersion: nodeup.BootstrapAPIVersion,
			Certs:      map[string]string{"kubelet": generateRSAPubKeyPEM(t, 2048)},
		})
		rec := httptest.NewRecorder()
		srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(body)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for unowned VM, got %d", rec.Code)
		}
	})

	t.Run("NotReady node with durable bootstrapped annotation denied with 409", func(t *testing.T) {
		srv, _, _ := newTestServer(t, &stubVerifier{
			fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
				return &bootstrap.VerifyResult{NodeName: "node-notready-bootstrapped", InstanceGroupName: "nodes"}, nil
			},
		}, kubeClient, nil)
		body, _ := json.Marshal(nodeup.BootstrapRequest{APIVersion: nodeup.BootstrapAPIVersion})
		rec := httptest.NewRecorder()
		srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 for previously bootstrapped NotReady node, got %d", rec.Code)
		}
	})

	t.Run("blind error hides internal details", func(t *testing.T) {
		srv, _, _ := newTestServer(t, &stubVerifier{
			fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
				return nil, fmt.Errorf("super-secret-internal-token-detail")
			},
		}, kubeClient, nil)
		rec := httptest.NewRecorder()
		srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", strings.NewReader("{}")))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "super-secret-internal") {
			t.Fatalf("response leaked internal error: %q", rec.Body.String())
		}
	})
}

func TestBootstrapCertIssuanceValidationAndCSRPoP(t *testing.T) {
	srv, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			return &bootstrap.VerifyResult{
				NodeName:          "worker-1",
				InstanceGroupName: "nodes",
				CertificateNames:  []string{"worker-1", "10.0.0.10"},
			}, nil
		},
	}, nil, func(o *config.Options) {
		o.Server.CertValidityHours = 7 * 24
	})

	weakBody, _ := json.Marshal(nodeup.BootstrapRequest{
		APIVersion: nodeup.BootstrapAPIVersion,
		Certs:      map[string]string{"kubelet": generateRSAPubKeyPEM(t, 1024)},
	})
	rec := httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(weakBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 1024-bit RSA key, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "1024") {
		t.Fatalf("response leaked internal validation detail: %q", rec.Body.String())
	}

	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
	mislabeledPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: ecDER}))
	misBody, _ := json.Marshal(nodeup.BootstrapRequest{
		APIVersion: nodeup.BootstrapAPIVersion,
		Certs:      map[string]string{"kubelet": mislabeledPEM},
	})
	rec = httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(misBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for mislabeled PEM block, got %d", rec.Code)
	}

	badCSRBody, _ := json.Marshal(nodeup.BootstrapRequest{
		APIVersion: nodeup.BootstrapAPIVersion,
		Certs:      map[string]string{"kubelet": generateECDSACSRPEM(t, true)},
	})
	rec = httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(badCSRBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad CSR PoP signature, got %d", rec.Code)
	}

	validBody, _ := json.Marshal(nodeup.BootstrapRequest{
		APIVersion: nodeup.BootstrapAPIVersion,
		KeypairIDs: map[string]string{fi.CertificateIDCA: "kp-1"},
		Certs: map[string]string{
			"kubelet":        generateRSAPubKeyPEM(t, 2048),
			"kubelet-server": generateECDSACSRPEM(t, false),
		},
	})
	rec = httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(validBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid cert issuance, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp nodeup.BootstrapResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshaling response: %v", err)
	}
	for _, certName := range []string{"kubelet", "kubelet-server"} {
		block, _ := pem.Decode([]byte(resp.Certs[certName]))
		if block == nil {
			t.Fatalf("missing PEM cert for %q", certName)
		}
		parsed, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("parsing issued cert %q: %v", certName, err)
		}
		if parsed.IsCA {
			t.Fatalf("issued cert %q unexpectedly has IsCA=true", certName)
		}
		if time.Until(parsed.NotAfter) > 10*24*time.Hour {
			t.Fatalf("expected short-lived cert (<=10d), got NotAfter=%v", parsed.NotAfter)
		}
	}
}

func TestBytesTTLCacheSingleflight(t *testing.T) {
	cache := newBytesTTLCache("test", time.Minute, 16)
	var calls atomic.Int32
	gate := make(chan struct{})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := cache.GetOrLoad(context.Background(), "ig-a", func(context.Context) ([]byte, error) {
				calls.Add(1)
				<-gate
				return []byte("payload"), nil
			})
			if err != nil {
				t.Errorf("GetOrLoad error: %v", err)
				return
			}
			if string(data) != "payload" {
				t.Errorf("got %q, want payload", string(data))
			}
			data[0] = 'X'
		}()
	}

	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 8 concurrent calls into 1, got %d", got)
	}

	data, err := cache.GetOrLoad(context.Background(), "ig-a", func(context.Context) ([]byte, error) {
		calls.Add(1)
		return []byte("new"), nil
	})
	if err != nil || string(data) != "payload" || calls.Load() != 1 {
		t.Fatalf("expected cached 'payload' with 1 total load, got %q err=%v calls=%d", string(data), err, calls.Load())
	}
}

func TestLameDuckHealthCheck(t *testing.T) {
	srv, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			return nil, nil
		},
	}, nil, nil)

	rec := httptest.NewRecorder()
	srv.healthCheck(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 before shutdown, got %d", rec.Code)
	}

	srv.shuttingDown.Store(true)
	rec = httptest.NewRecorder()
	srv.healthCheck(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 in lame-duck mode, got %d", rec.Code)
	}
}

func TestBootstrapReplayCommitAndRollbackOnFailure(t *testing.T) {
	srv, _, _ := newTestServer(t, &stubVerifier{
		fn: func(context.Context, *http.Request, string, []byte) (*bootstrap.VerifyResult, error) {
			return &bootstrap.VerifyResult{
				NodeName:          "worker-replay",
				InstanceGroupName: "nodes",
				ReplayKey:         "gce-tpm:deadbeef",
			}, nil
		},
	}, nil, nil)

	// 1. Downstream failure (wrong APIVersion -> 400) must roll back the ReplayKey so retry works.
	badBody, _ := json.Marshal(nodeup.BootstrapRequest{APIVersion: "wrong/v0"})
	rec := httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad APIVersion, got %d", rec.Code)
	}

	// 2. Retry with the exact same ReplayKey succeeds once downstream passes.
	okBody, _ := json.Marshal(nodeup.BootstrapRequest{
		APIVersion: nodeup.BootstrapAPIVersion,
		Certs:      map[string]string{"kubelet": generateRSAPubKeyPEM(t, 2048)},
	})
	rec = httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(okBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on retry after rollback, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Replaying the completed token must now be rejected with 403.
	rec = httptest.NewRecorder()
	srv.bootstrap(rec, httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(okBody)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on replay of completed bootstrap token, got %d", rec.Code)
	}
}
