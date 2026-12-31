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

package kopscontrollerclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/kops/pkg/apis/nodeup"
)

type stubAuthenticator struct{}

func (stubAuthenticator) CreateToken([]byte) (string, error) {
	return "stub-token", nil
}

func TestResolveRegionalBaseURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bootstrap/endpoint" || r.URL.Query().Get("region") != "europe-west4" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(RegionalBootstrapEndpoint{
			Region:  "europe-west4",
			Address: "10.2.0.10:3988",
			Healthy: true,
		})
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	c := &Client{BaseURL: *base, httpClient: srv.Client()}

	got := c.ResolveRegionalBaseURL(context.Background(), "europe-west4")
	if got.Host != "10.2.0.10:3988" {
		t.Fatalf("Host = %q, want 10.2.0.10:3988", got.Host)
	}

	fallback := c.ResolveRegionalBaseURL(context.Background(), "unknown-region")
	if fallback.Host != base.Host {
		t.Fatalf("fallback Host = %q, want %q", fallback.Host, base.Host)
	}
}

func TestClientQuery_FallsBackToBaseURLWhenResolvedRegionalEndpointDown(t *testing.T) {
	var bootstrapHits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootstrap/endpoint":
			_ = json.NewEncoder(w).Encode(RegionalBootstrapEndpoint{
				Region:  "europe-west4",
				Address: "127.0.0.1:1",
				Healthy: true,
			})
		case "/bootstrap":
			bootstrapHits++
			_ = json.NewEncoder(w).Encode(nodeup.BootstrapResponse{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	c := &Client{
		BaseURL:       *base,
		LocalRegion:   "europe-west4",
		Authenticator: stubAuthenticator{},
		httpClient:    srv.Client(),
		Backoff: wait.Backoff{
			Duration: 10 * time.Millisecond,
			Steps:    3,
		},
	}

	var resp nodeup.BootstrapResponse
	if err := c.Query(context.Background(), nil, &nodeup.BootstrapRequest{}, &resp); err != nil {
		t.Fatalf("Query should fall back to primary BaseURL when regional endpoint is unreachable: %v", err)
	}
	if bootstrapHits != 1 {
		t.Fatalf("bootstrapHits = %d, want 1", bootstrapHits)
	}
}

func TestClientQuery_FallsBackToBaseURLOnRegional5xx(t *testing.T) {
	regionalSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusServiceUnavailable)
	}))
	defer regionalSrv.Close()
	regionalURL, _ := url.Parse(regionalSrv.URL)

	var primaryHits int
	primarySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootstrap/endpoint":
			_ = json.NewEncoder(w).Encode(RegionalBootstrapEndpoint{
				Region:  "europe-west4",
				Address: regionalURL.Host,
				Healthy: true,
			})
		case "/bootstrap":
			primaryHits++
			_ = json.NewEncoder(w).Encode(nodeup.BootstrapResponse{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer primarySrv.Close()

	base, _ := url.Parse(primarySrv.URL)
	hc := primarySrv.Client()
	// Trust both httptest TLS certificates.
	if tr, ok := hc.Transport.(*http.Transport); ok && tr.TLSClientConfig != nil {
		tr.TLSClientConfig.RootCAs.AddCert(regionalSrv.Certificate())
	}
	c := &Client{
		BaseURL:       *base,
		LocalRegion:   "europe-west4",
		Authenticator: stubAuthenticator{},
		httpClient:    hc,
		Backoff: wait.Backoff{
			Duration: 10 * time.Millisecond,
			Steps:    3,
		},
	}

	var resp nodeup.BootstrapResponse
	if err := c.Query(context.Background(), nil, &nodeup.BootstrapRequest{}, &resp); err != nil {
		t.Fatalf("Query should fall back to primary BaseURL on regional 503: %v", err)
	}
	if primaryHits != 1 {
		t.Fatalf("primaryHits = %d, want 1", primaryHits)
	}
}
