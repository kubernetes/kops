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
)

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
