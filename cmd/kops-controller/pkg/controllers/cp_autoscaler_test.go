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
	"testing"
	"time"
)

func TestComputeControlPlaneReplicas(t *testing.T) {
	tests := []struct {
		nodes int
		want  int
	}{
		{0, 3},
		{500, 3},
		{3000, 3},
		{5000, 5},
		{10000, 10},
		{25000, 12},
	}
	for _, tc := range tests {
		if got := ComputeControlPlaneReplicas(tc.nodes, 1000, 3, 12); got != tc.want {
			t.Errorf("ComputeControlPlaneReplicas(%d) = %d, want %d", tc.nodes, got, tc.want)
		}
	}
}

func TestControlPlaneAutoscaler_ScaleUpAndCooldownHysteresis(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	liveNodes := 500
	var applied []int

	a := &ControlPlaneAutoscaler{
		MinReplicas:       3,
		MaxReplicas:       12,
		NodesPerReplica:   1000,
		ScaleDownCooldown: 10 * time.Minute,
		Now:               func() time.Time { return now },
		ObserveNodes:      func(_ context.Context) (int, error) { return liveNodes, nil },
		ApplyScale: func(_ context.Context, d int) error {
			applied = append(applied, d)
			return nil
		},
	}

	got, err := a.Step(context.Background())
	if err != nil || got != 3 {
		t.Fatalf("step1 = (%d, %v), want (3, nil)", got, err)
	}

	liveNodes = 6000
	got, err = a.Step(context.Background())
	if err != nil || got != 6 {
		t.Fatalf("step2 scale-up = (%d, %v), want (6, nil)", got, err)
	}

	// Drop nodes 2 minutes later: must hold at 6 during 10m cooldown.
	now = now.Add(2 * time.Minute)
	liveNodes = 500
	got, err = a.Step(context.Background())
	if err != nil || got != 6 {
		t.Fatalf("step3 during cooldown = (%d, %v), want (6, nil)", got, err)
	}

	// After cooldown elapses: must scale down to 3.
	now = now.Add(10 * time.Minute)
	got, err = a.Step(context.Background())
	if err != nil || got != 3 {
		t.Fatalf("step4 after cooldown = (%d, %v), want (3, nil)", got, err)
	}
	if len(applied) != 4 || applied[3] != 3 {
		t.Fatalf("applied = %v, want [3 6 6 3]", applied)
	}
}

func TestControlPlaneAutoscaler_ScalesDownFromObservedOverprovisionedState(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var gotDesired int
	a := &ControlPlaneAutoscaler{
		MinReplicas:       3,
		MaxReplicas:       12,
		NodesPerReplica:   1000,
		ScaleDownCooldown: 10 * time.Minute,
		Now:               func() time.Time { return now },
		ObserveNodes:      func(_ context.Context) (int, error) { return 500, nil },
		ObserveCurrent:    func(_ context.Context) (int, error) { return 9, nil },
		ApplyScale: func(_ context.Context, d int) error {
			gotDesired = d
			return nil
		},
	}
	got, err := a.Step(context.Background())
	if err != nil || got != 3 || gotDesired != 3 {
		t.Fatalf("got=(%d, %v) applied=%d, want (3, nil) applied=3", got, err, gotDesired)
	}
}
