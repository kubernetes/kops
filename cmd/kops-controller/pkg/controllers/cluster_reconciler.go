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
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/apis/kops"
)

// DriftItem describes a single detected divergence between desired kOps
// Cluster/InstanceGroup spec and observed live cluster state.
type DriftItem struct {
	Resource string
	Field    string
	Desired  string
	Observed string
}

// DriftDetector inspects live state and returns any drifted fields.
type DriftDetector func(ctx context.Context) ([]DriftItem, error)

// DriftRemediator applies corrective actions for detected drift.
type DriftRemediator func(ctx context.Context, drift []DriftItem) error

// ClusterReconciler continuously reconciles desired kOps cluster state against
// observed live state, supporting both dry-run audit mode and active remediation
// with bounded consecutive-error backoff.
type ClusterReconciler struct {
	Interval   time.Duration
	DryRun     bool
	Detect     DriftDetector
	Remediate  DriftRemediator
	MaxBackoff time.Duration

	mu          sync.Mutex
	lastDrift   []DriftItem
	lastErr     error
	reconciles  int
	remediated  int
	consecutive int
}

// ReconcileOnce executes a single drift-detection and optional remediation pass.
func (r *ClusterReconciler) ReconcileOnce(ctx context.Context) ([]DriftItem, error) {
	if r.Detect == nil {
		return nil, fmt.Errorf("ClusterReconciler.Detect is nil")
	}
	drift, err := r.Detect(ctx)
	r.mu.Lock()
	r.reconciles++
	if err != nil {
		r.lastErr = err
		r.consecutive++
		r.mu.Unlock()
		return nil, err
	}
	r.lastDrift = append([]DriftItem(nil), drift...)
	r.mu.Unlock()

	if len(drift) > 0 && !r.DryRun && r.Remediate != nil {
		if err := r.Remediate(ctx, drift); err != nil {
			r.mu.Lock()
			r.lastErr = err
			r.consecutive++
			r.mu.Unlock()
			return drift, err
		}
		r.mu.Lock()
		r.remediated += len(drift)
		r.mu.Unlock()
	}

	r.mu.Lock()
	r.lastErr = nil
	r.consecutive = 0
	r.mu.Unlock()
	return drift, nil
}

// NextDelay returns the delay before the next reconcile tick, applying
// exponential backoff capped at MaxBackoff after consecutive errors.
func (r *ClusterReconciler) NextDelay() time.Duration {
	r.mu.Lock()
	errs := r.consecutive
	r.mu.Unlock()
	base := r.Interval
	if base <= 0 {
		base = 30 * time.Second
	}
	maxD := r.MaxBackoff
	if maxD <= 0 {
		maxD = 5 * time.Minute
	}
	d := base
	for i := 0; i < errs && d < maxD; i++ {
		d *= 2
		if d > maxD {
			d = maxD
		}
	}
	return d
}

// Stats returns total reconcile passes, remediated drift items, and last error.
func (r *ClusterReconciler) Stats() (reconciles int, remediated int, lastErr error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reconciles, r.remediated, r.lastErr
}

// NeedLeaderElection ensures only the active kops-controller leader runs continuous reconciliation.
func (r *ClusterReconciler) NeedLeaderElection() bool { return true }

// DetectInstanceGroupMinSizeDrift compares desired InstanceGroup.spec.minSize
// against live corev1.Node counts per kops.k8s.io/instancegroup label.
// Karpenter-managed InstanceGroups are skipped because they scale dynamically via NodeClaims.
func DetectInstanceGroupMinSizeDrift(igs []kops.InstanceGroup, nodes []corev1.Node) []DriftItem {
	counts := make(map[string]int32, len(igs))
	for i := range nodes {
		if ig := nodes[i].Labels["kops.k8s.io/instancegroup"]; ig != "" {
			counts[ig]++
		}
	}
	var drift []DriftItem
	for i := range igs {
		ig := &igs[i]
		if ig.Spec.Manager == kops.InstanceManagerKarpenter || ig.Spec.Role == kops.InstanceGroupRoleBastion || ig.Spec.MinSize == nil {
			continue
		}
		obs := counts[ig.Name]
		if obs < *ig.Spec.MinSize {
			drift = append(drift, DriftItem{
				Resource: "InstanceGroup/" + ig.Name,
				Field:    "spec.minSize",
				Desired:  fmt.Sprintf("%d", *ig.Spec.MinSize),
				Observed: fmt.Sprintf("%d", obs),
			})
		}
	}
	return drift
}

// DetectUnhealthyNodes returns DriftItems for corev1.Nodes whose NodeReady
// condition has been False or Unknown for at least gracePeriod.
func DetectUnhealthyNodes(nodes []corev1.Node, gracePeriod time.Duration, now time.Time) []DriftItem {
	if gracePeriod <= 0 {
		gracePeriod = 5 * time.Minute
	}
	var drift []DriftItem
	for i := range nodes {
		n := &nodes[i]
		if _, isCP := n.Labels["node-role.kubernetes.io/control-plane"]; isCP {
			continue
		}
		if _, isAPI := n.Labels["node-role.kubernetes.io/api-server"]; isAPI {
			continue
		}
		if _, already := n.Annotations["kops.k8s.io/auto-repair-requested"]; already {
			continue
		}
		for _, cond := range n.Status.Conditions {
			if cond.Type != corev1.NodeReady {
				continue
			}
			if cond.Status != corev1.ConditionTrue && !cond.LastTransitionTime.IsZero() && now.Sub(cond.LastTransitionTime.Time) >= gracePeriod {
				drift = append(drift, DriftItem{
					Resource: "Node/" + n.Name,
					Field:    "status.conditions[Ready]",
					Desired:  string(corev1.ConditionTrue),
					Observed: string(cond.Status),
				})
			}
		}
	}
	return drift
}

// CapDriftItems limits remediation blast radius to at most maxItems per cycle.
func CapDriftItems(items []DriftItem, maxItems int) []DriftItem {
	if maxItems <= 0 || len(items) <= maxItems {
		return items
	}
	return items[:maxItems]
}

// Start implements controller-runtime's manager.Runnable loop.
func (r *ClusterReconciler) Start(ctx context.Context) error {
	for {
		if _, err := r.ReconcileOnce(ctx); err != nil {
			klog.Warningf("cluster reconciler cycle failed: %v", err)
		}
		timer := time.NewTimer(r.NextDelay())
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}
