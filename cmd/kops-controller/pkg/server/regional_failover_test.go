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
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"k8s.io/kops/pkg/bootstrap"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type stubVerifier struct {
	err       error
	replayKey string
}

func (v stubVerifier) VerifyToken(_ context.Context, _ *http.Request, _ string, _ []byte) (*bootstrap.VerifyResult, error) {
	if v.err != nil {
		return nil, v.err
	}
	return &bootstrap.VerifyResult{NodeName: "test-node", ReplayKey: v.replayKey}, nil
}

type failingGetClient struct {
	client.Client
	err error
}

func (f failingGetClient) Get(_ context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	return f.err
}

func TestResolveBootstrapEndpoint_PrefersLocalRegion(t *testing.T) {
	eps := []RegionalEndpoint{
		{Region: "us-central1", Address: "10.1.0.10:3988", Priority: 1, Healthy: true},
		{Region: "europe-west4", Address: "10.2.0.10:3988", Priority: 5, Healthy: true},
	}
	got, err := ResolveBootstrapEndpoint("europe-west4", eps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Region != "europe-west4" || got.Address != "10.2.0.10:3988" {
		t.Errorf("got %+v, want europe-west4", got)
	}
}

func TestResolveBootstrapEndpoint_FailsOverWhenLocalUnhealthy(t *testing.T) {
	eps := []RegionalEndpoint{
		{Region: "europe-west4", Address: "10.2.0.10:3988", Priority: 1, Healthy: false},
		{Region: "us-east1", Address: "10.3.0.10:3988", Priority: 2, Healthy: true},
		{Region: "us-central1", Address: "10.1.0.10:3988", Priority: 1, Healthy: true},
	}
	got, err := ResolveBootstrapEndpoint("europe-west4", eps)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Region != "us-central1" {
		t.Errorf("got %+v, want failover to us-central1", got)
	}
}

func TestResolveBootstrapEndpoint_AllUnhealthyErrors(t *testing.T) {
	eps := []RegionalEndpoint{
		{Region: "us-central1", Address: "10.1.0.10:3988", Healthy: false},
	}
	if _, err := ResolveBootstrapEndpoint("us-central1", eps); err == nil {
		t.Fatalf("expected error when no healthy endpoints exist")
	}
}

func TestBootstrapEndpointHandler(t *testing.T) {
	s := &Server{
		verifier: stubVerifier{},
		regionalEndpoints: []RegionalEndpoint{
			{Region: "us-central1", Address: "10.1.0.10:3988", Priority: 1, Healthy: true},
			{Region: "europe-west4", Address: "10.2.0.10:3988", Priority: 2, Healthy: true},
		},
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/bootstrap/endpoint?region=europe-west4", nil)
	s.bootstrapEndpoint(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got RegionalEndpoint
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Region != "europe-west4" {
		t.Errorf("region = %q, want europe-west4", got.Region)
	}

	s.verifier = stubVerifier{err: errors.New("bad token")}
	rec2 := httptest.NewRecorder()
	s.bootstrapEndpoint(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("unauthorized status = %d, want 403", rec2.Code)
	}
}

func TestBootstrap_MaxBytesReplayRollbackAndAdmission(t *testing.T) {
	t.Run("rejects oversized body >1MiB", func(t *testing.T) {
		s := &Server{verifier: stubVerifier{}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(make([]byte, (1<<20)+1024)))
		s.bootstrap(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("oversized body status = %d, want 400", rec.Code)
		}
	})

	t.Run("rolls back ReplayCache on downstream failure", func(t *testing.T) {
		rc := bootstrap.NewReplayCache(10*time.Minute, 100)
		s := &Server{
			verifier:       stubVerifier{replayKey: "gce-tpm:retryable"},
			uncachedClient: failingGetClient{err: errors.New("apiserver transient error")},
			replayCache:    rc,
		}
		for attempt := 1; attempt <= 2; attempt++ {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader([]byte(`{}`)))
			s.bootstrap(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("attempt %d: status = %d, want 500 (not 403 replay)", attempt, rec.Code)
			}
		}
	})

	t.Run("sheds load with 429 Retry-After when gate saturated", func(t *testing.T) {
		gate := newBootstrapGate(1, 10*time.Millisecond)
		release, ok := gate.Acquire(context.Background())
		if !ok {
			t.Fatal("failed to saturate test gate")
		}
		defer release()

		s := &Server{gate: gate, verifier: stubVerifier{}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader([]byte(`{}`)))
		s.bootstrap(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("gate saturated: status=%d retry-after=%q, want 429 with Retry-After", rec.Code, rec.Header().Get("Retry-After"))
		}
	})

	t.Run("enforces per-IP limiter with 429 Retry-After", func(t *testing.T) {
		s := &Server{ipLimiter: newIPRateLimiter(0.01, 1), verifier: stubVerifier{err: errors.New("denied")}}
		req1 := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader([]byte(`{}`)))
		req1.RemoteAddr = "10.0.0.5:12345"
		rec1 := httptest.NewRecorder()
		s.bootstrap(rec1, req1)
		if rec1.Code != http.StatusForbidden {
			t.Fatalf("first request status = %d, want 403", rec1.Code)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader([]byte(`{}`)))
		req2.RemoteAddr = "10.0.0.5:12346"
		rec2 := httptest.NewRecorder()
		s.bootstrap(rec2, req2)
		if rec2.Code != http.StatusTooManyRequests || rec2.Header().Get("Retry-After") == "" {
			t.Fatalf("second request status=%d retry-after=%q, want 429 with Retry-After", rec2.Code, rec2.Header().Get("Retry-After"))
		}
	})
}
