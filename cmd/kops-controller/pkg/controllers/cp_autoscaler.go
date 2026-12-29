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
)

// ControlPlaneAutoscaler continuously computes desired control-plane (apiserver)
// replica count from live cluster node count, with scale-down cooldown hysteresis
// to prevent replica flapping during transient node churn.
type ControlPlaneAutoscaler struct {
	Interval          time.Duration
	MinReplicas       int
	MaxReplicas       int
	NodesPerReplica   int
	ScaleDownCooldown time.Duration
	DryRun            bool

	ObserveNodes   func(ctx context.Context) (int, error)
	ObserveCurrent func(ctx context.Context) (int, error)
	ApplyScale     func(ctx context.Context, desired int) error
	Now            func() time.Time

	mu            sync.Mutex
	current       int
	lastScaleUpAt time.Time
}

// ComputeControlPlaneReplicas calculates target apiserver replicas for liveNodes
// clamped to [minReplicas, maxReplicas].
func ComputeControlPlaneReplicas(liveNodes, nodesPerReplica, minReplicas, maxReplicas int) int {
	if minReplicas <= 0 {
		minReplicas = 3
	}
	if maxReplicas < minReplicas {
		maxReplicas = minReplicas
	}
	if nodesPerReplica <= 0 {
		nodesPerReplica = 1000
	}
	if liveNodes <= 0 {
		return minReplicas
	}
	desired := (liveNodes + nodesPerReplica - 1) / nodesPerReplica
	if desired < minReplicas {
		return minReplicas
	}
	if desired > maxReplicas {
		return maxReplicas
	}
	return desired
}

// Step observes live nodes and returns the target replica count after applying
// scale-down cooldown hysteresis.
func (a *ControlPlaneAutoscaler) Step(ctx context.Context) (int, error) {
	if a.ObserveNodes == nil {
		return 0, fmt.Errorf("ControlPlaneAutoscaler.ObserveNodes is nil")
	}
	nodes, err := a.ObserveNodes(ctx)
	if err != nil {
		return 0, err
	}
	nowFn := a.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	desired := ComputeControlPlaneReplicas(nodes, a.NodesPerReplica, a.MinReplicas, a.MaxReplicas)

	var observedCurrent int
	if a.ObserveCurrent != nil {
		if cur, err := a.ObserveCurrent(ctx); err == nil && cur > 0 {
			observedCurrent = cur
		}
	}

	a.mu.Lock()
	if a.current == 0 {
		if observedCurrent > 0 {
			a.current = observedCurrent
		} else {
			a.current = desired
		}
	}
	cooldown := a.ScaleDownCooldown
	if cooldown <= 0 {
		cooldown = 10 * time.Minute
	}
	if desired > a.current {
		a.lastScaleUpAt = now
		a.current = desired
	} else if desired < a.current {
		if now.Sub(a.lastScaleUpAt) < cooldown {
			desired = a.current
		} else {
			a.current = desired
		}
	}
	a.mu.Unlock()

	if !a.DryRun && a.ApplyScale != nil {
		if err := a.ApplyScale(ctx, desired); err != nil {
			return desired, err
		}
	}
	return desired, nil
}

// NeedLeaderElection ensures only the active kops-controller leader runs autoscaling.
func (a *ControlPlaneAutoscaler) NeedLeaderElection() bool { return true }

// Start implements controller-runtime's manager.Runnable.
func (a *ControlPlaneAutoscaler) Start(ctx context.Context) error {
	interval := a.Interval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	for {
		_, _ = a.Step(ctx)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}
