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
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
)

type stubAuthenticator struct{}

func (stubAuthenticator) CreateToken([]byte) (string, error) {
	return "test-token", nil
}

func newTestClient(t *testing.T, srv *httptest.Server, backoff wait.Backoff) *Client {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: srv.Certificate().Raw,
	})
	c := New(stubAuthenticator{}, certPEM, *u)
	c.Backoff = backoff
	t.Cleanup(c.Close)
	return c
}

func TestDefaultBackoffJitter(t *testing.T) {
	if DefaultBackoff.Jitter != 0.5 {
		t.Fatalf("DefaultBackoff.Jitter = %v, want 0.5", DefaultBackoff.Jitter)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		header string
		maxCap time.Duration
		want   time.Duration
		wantOK bool
	}{
		{
			name:   "empty header",
			header: "",
			maxCap: 30 * time.Second,
			wantOK: false,
		},
		{
			name:   "invalid header",
			header: "not-a-delay",
			maxCap: 30 * time.Second,
			wantOK: false,
		},
		{
			name:   "integer seconds",
			header: "5",
			maxCap: 30 * time.Second,
			want:   5 * time.Second,
			wantOK: true,
		},
		{
			name:   "zero seconds clamped to minimum",
			header: "0",
			maxCap: 30 * time.Second,
			want:   100 * time.Millisecond,
			wantOK: true,
		},
		{
			name:   "large seconds clamped to cap",
			header: "120",
			maxCap: 30 * time.Second,
			want:   30 * time.Second,
			wantOK: true,
		},
		{
			name:   "http date future",
			header: now.Add(4 * time.Second).Format(http.TimeFormat),
			maxCap: 30 * time.Second,
			want:   4 * time.Second,
			wantOK: true,
		},
		{
			name:   "http date past clamped to minimum",
			header: now.Add(-10 * time.Second).Format(http.TimeFormat),
			maxCap: 30 * time.Second,
			want:   100 * time.Millisecond,
			wantOK: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfter(tc.header, now, tc.maxCap)
			if ok != tc.wantOK {
				t.Fatalf("parseRetryAfter(%q) ok = %v, want %v", tc.header, ok, tc.wantOK)
			}
			if got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func TestQuery429WithRetryAfterSucceeds(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	defer srv.Close()

	c := newTestClient(t, srv, wait.Backoff{
		Duration: 10 * time.Millisecond,
		Factor:   2,
		Jitter:   0,
		Cap:      150 * time.Millisecond,
		Steps:    4,
	})

	start := time.Now()
	var resp map[string]string
	if err := c.Query(context.Background(), map[string]string{"hello": "world"}, &resp); err != nil {
		t.Fatalf("Query() error = %v, want nil", err)
	}
	elapsed := time.Since(start)

	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	if resp["status"] != "ok" {
		t.Fatalf("resp = %v, want status=ok", resp)
	}
	// Retry-After: 1s is clamped to Cap (150ms) plus 0..25% positive jitter.
	if elapsed < 140*time.Millisecond {
		t.Fatalf("elapsed = %v, expected >= 140ms to honor clamped Retry-After", elapsed)
	}
}

func TestQuery503RetriesWithBackoff(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			http.Error(w, "temporarily overloaded", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "recovered"})
	}))
	defer srv.Close()

	c := newTestClient(t, srv, wait.Backoff{
		Duration: 10 * time.Millisecond,
		Factor:   2,
		Jitter:   0.5,
		Cap:      200 * time.Millisecond,
		Steps:    5,
	})

	var resp map[string]string
	if err := c.Query(context.Background(), map[string]string{"node": "n1"}, &resp); err != nil {
		t.Fatalf("Query() error = %v, want nil", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	if resp["status"] != "recovered" {
		t.Fatalf("resp = %v, want status=recovered", resp)
	}
}

func TestQuerySustained429RetryGuardAndContextCancel(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		n := len(times)
		mu.Unlock()

		// Cancel context shortly after the 3rd attempt enters its RetryGuard-scaled sleep.
		if n == 3 {
			go func() {
				time.Sleep(15 * time.Millisecond)
				cancel()
			}()
		}
		http.Error(w, "still overloaded", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := newTestClient(t, srv, wait.Backoff{
		Duration: 30 * time.Millisecond,
		Factor:   1,
		Jitter:   0,
		Cap:      500 * time.Millisecond,
		Steps:    10,
	})

	start := time.Now()
	var resp map[string]string
	err := c.Query(ctx, map[string]string{"node": "n1"}, &resp)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Query() error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("Query() took %v after cancel, expected prompt abort", elapsed)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(times) != 3 {
		t.Fatalf("attempts = %d, want 3", len(times))
	}
	gap1 := times[1].Sub(times[0])
	gap2 := times[2].Sub(times[1])
	// First overload waits ~30ms; second consecutive overload triggers 2x RetryGuard multiplier (~60ms).
	if gap2 < 50*time.Millisecond || gap2 <= gap1 {
		t.Fatalf("expected sustained overload multiplier on 2nd gap: gap1=%v gap2=%v", gap1, gap2)
	}
}

func TestQuery400FailsImmediatelyWithoutRetry(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	c := newTestClient(t, srv, wait.Backoff{
		Duration: 10 * time.Millisecond,
		Factor:   2,
		Jitter:   0,
		Cap:      100 * time.Millisecond,
		Steps:    5,
	})

	var resp map[string]string
	err := c.Query(context.Background(), map[string]string{"bad": "req"}, &resp)
	if err == nil {
		t.Fatal("Query() error = nil, want non-nil for 400")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}

func TestQuery409InvokesConflictHandler(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "already bootstrapped", http.StatusConflict)
	}))
	defer srv.Close()

	c := newTestClient(t, srv, wait.Backoff{
		Duration: 10 * time.Millisecond,
		Factor:   2,
		Jitter:   0,
		Cap:      100 * time.Millisecond,
		Steps:    5,
	})
	var conflictCalled atomic.Bool
	c.onConflict = func() {
		conflictCalled.Store(true)
	}

	var resp map[string]string
	_ = c.Query(context.Background(), map[string]string{"node": "n1"}, &resp)

	if !conflictCalled.Load() {
		t.Fatal("expected onConflict handler to be invoked on HTTP 409")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
}
