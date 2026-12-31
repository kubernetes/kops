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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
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

func TestDetectInstanceGroupMinSizeDrift_SkipsKarpenter(t *testing.T) {
	igs := []kops.InstanceGroup{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "apiserver-us-central1-a"},
			Spec:       kops.InstanceGroupSpec{MinSize: new(int32(3))},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "xnode-n4-us-central1-a"},
			Spec: kops.InstanceGroupSpec{
				Manager: kops.InstanceManagerKarpenter,
				MinSize: new(int32(10)),
			},
		},
	}
	nodes := []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kops.k8s.io/instancegroup": "apiserver-us-central1-a"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "n2", Labels: map[string]string{"kops.k8s.io/instancegroup": "apiserver-us-central1-a"}}},
	}
	drift := DetectInstanceGroupMinSizeDrift(igs, nodes)
	if len(drift) != 1 || drift[0].Resource != "InstanceGroup/apiserver-us-central1-a" || drift[0].Observed != "2" {
		t.Fatalf("unexpected drift = %+v", drift)
	}
}

func TestDetectUnhealthyNodesAndCap(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nodes := []corev1.Node{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "healthy"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(now.Add(-20 * time.Minute)),
			}}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "transient-notready"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-2 * time.Minute)),
			}}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "wedged-1"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(now.Add(-10 * time.Minute)),
			}}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "wedged-2"},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-15 * time.Minute)),
			}}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cp-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-20 * time.Minute)),
			}}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "already-repaired", Annotations: map[string]string{"kops.k8s.io/auto-repair-requested": "2026-12-29T11:50:00Z"}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-20 * time.Minute)),
			}}},
		},
	}
	drift := DetectUnhealthyNodes(nodes, 5*time.Minute, now)
	if len(drift) != 2 {
		t.Fatalf("len(drift) = %d, want 2 (%+v)", len(drift), drift)
	}
	capped := CapDriftItems(drift, 1)
	if len(capped) != 1 || capped[0].Resource != "Node/wedged-1" {
		t.Fatalf("capped = %+v, want [Node/wedged-1]", capped)
	}
}
