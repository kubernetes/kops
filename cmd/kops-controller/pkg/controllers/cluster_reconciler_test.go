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

package controllers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClusterReconciler_DetectsAndRemediatesDrift(t *testing.T) {
	drifted := []DriftItem{{
		Resource: "InstanceGroup/apiserver-us-central1-a",
		Field:    "spec.minSize",
		Desired:  "3",
		Observed: "2",
	}}
	remediated := false
	r := &ClusterReconciler{
		Interval: 10 * time.Second,
		Detect: func(_ context.Context) ([]DriftItem, error) {
			if remediated {
				return nil, nil
			}
			return drifted, nil
		},
		Remediate: func(_ context.Context, items []DriftItem) error {
			if len(items) != 1 {
				t.Fatalf("expected 1 drift item, got %d", len(items))
			}
			remediated = true
			return nil
		},
	}

	got, err := r.ReconcileOnce(context.Background())
	if err != nil || len(got) != 1 || !remediated {
		t.Fatalf("first reconcile: got=%v err=%v remediated=%v", got, err, remediated)
	}
	got, err = r.ReconcileOnce(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("second reconcile should converge: got=%v err=%v", got, err)
	}
	runs, fixed, lastErr := r.Stats()
	if runs != 2 || fixed != 1 || lastErr != nil {
		t.Errorf("Stats() = (%d, %d, %v), want (2, 1, nil)", runs, fixed, lastErr)
	}
}

func TestClusterReconciler_DryRunSkipsRemediationAndBackoffCaps(t *testing.T) {
	called := false
	r := &ClusterReconciler{
		Interval:   10 * time.Second,
		MaxBackoff: 30 * time.Second,
		DryRun:     true,
		Detect: func(_ context.Context) ([]DriftItem, error) {
			return []DriftItem{{Resource: "Cluster/siafu", Field: "spec.kubeAPIServer.anonymousAuth", Desired: "false", Observed: "true"}}, nil
		},
		Remediate: func(_ context.Context, _ []DriftItem) error {
			called = true
			return nil
		},
	}
	if _, err := r.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("dry-run reconcile failed: %v", err)
	}
	if called {
		t.Errorf("DryRun=true must not invoke Remediate")
	}

	r.Detect = func(_ context.Context) ([]DriftItem, error) { return nil, errors.New("api unavailable") }
	_, _ = r.ReconcileOnce(context.Background())
	if d := r.NextDelay(); d != 20*time.Second {
		t.Errorf("after 1 err NextDelay = %v, want 20s", d)
	}
	_, _ = r.ReconcileOnce(context.Background())
	if d := r.NextDelay(); d != 30*time.Second {
		t.Errorf("after 2 errs NextDelay = %v, want capped 30s", d)
	}
}
