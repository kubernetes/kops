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

package nodetasks

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/kopscontrollerclient"
	"k8s.io/kops/upup/pkg/fi"
)

type fakeAuthenticator struct{}

func (fakeAuthenticator) CreateToken([]byte) (string, error) {
	return "fake-token", nil
}

func newTestTLSBootstrapServer(t *testing.T, dnsName string) (*httptest.Server, []byte, []byte) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caTmpl, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	srvCert := tls.Certificate{
		Certificate: [][]byte{srvDER},
		PrivateKey:  srvKey,
	}

	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req nodeup.BootstrapRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := nodeup.BootstrapResponse{
			Certs: map[string]string{},
		}
		for name := range req.Certs {
			resp.Certs[name] = string(leafPEM)
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{srvCert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv, caPEM, leafPEM
}

func TestBootstrapClientTask_QueriesServersByIPWithTLSServerName(t *testing.T) {
	const tlsServerName = "kops-controller.internal.example.k8s.local"
	srv, caPEM, _ := newTestTLSBootstrapServer(t, tlsServerName)

	// Bind and immediately close a local listener to get a guaranteed-unreachable server URL.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	unreachableURL := "https://" + ln.Addr().String() + "/"
	_ = ln.Close()

	client := kopscontrollerclient.NewWithTLSServerName(fakeAuthenticator{}, caPEM, url.URL{}, tlsServerName)
	client.Backoff = wait.Backoff{Duration: time.Millisecond, Factor: 1, Steps: 1}

	certRes := &fi.NodeupTaskDependentResource{}
	keyRes := &fi.NodeupTaskDependentResource{}
	task := &BootstrapClientTask{
		Client:  client,
		Servers: []string{unreachableURL, srv.URL + "/"},
		Certs: map[string]*BootstrapCert{
			"kubelet": {Cert: certRes, Key: keyRes},
		},
	}

	ctx, err := fi.NewNodeupContext(context.Background(), nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewNodeupContext failed: %v", err)
	}
	if err := task.Run(ctx); err != nil {
		t.Fatalf("BootstrapClientTask.Run failed: %v", err)
	}
	if certRes.Resource == nil || keyRes.Resource == nil {
		t.Fatalf("expected cert and key resources to be populated")
	}
}
