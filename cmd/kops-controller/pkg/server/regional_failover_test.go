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

import "testing"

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
