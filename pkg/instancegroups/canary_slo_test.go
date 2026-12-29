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

package instancegroups

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestPlanCanaryWaves(t *testing.T) {
	waves := PlanCanaryWaves([]string{"nodes-c", "nodes-a", "nodes-b"}, true)
	if len(waves) != 2 {
		t.Fatalf("len(waves) = %d, want 2", len(waves))
	}
	if !waves[0].Canary || !reflect.DeepEqual(waves[0].InstanceGroups, []string{"nodes-a"}) {
		t.Errorf("wave[0] = %+v, want canary [nodes-a]", waves[0])
	}
	if waves[1].Canary || !reflect.DeepEqual(waves[1].InstanceGroups, []string{"nodes-b", "nodes-c"}) {
		t.Errorf("wave[1] = %+v, want fleet [nodes-b nodes-c]", waves[1])
	}
}

func TestExecuteCanaryRollout_AbortsOnSLOGateFailure(t *testing.T) {
	waves := PlanCanaryWaves([]string{"nodes-a", "nodes-b", "nodes-c"}, true)
	var updated []string
	err := ExecuteCanaryRollout(
		context.Background(),
		waves,
		func(_ context.Context, w CanaryWave) error {
			updated = append(updated, w.Name)
			return nil
		},
		func(_ context.Context, waveName string) error {
			return errors.New("apiserver 5xx rate 2.1% > 0.5% SLO")
		},
	)
	if err == nil {
		t.Fatalf("expected error from failing SLO gate")
	}
	if len(updated) != 1 || updated[0] != "canary:nodes-a" {
		t.Fatalf("updated waves = %v, want only [canary:nodes-a]", updated)
	}
}

func TestExecuteCanaryRollout_CompletesWhenSLOPasses(t *testing.T) {
	waves := PlanCanaryWaves([]string{"nodes-a", "nodes-b"}, true)
	var updated []string
	err := ExecuteCanaryRollout(
		context.Background(),
		waves,
		func(_ context.Context, w CanaryWave) error {
			updated = append(updated, w.Name)
			return nil
		},
		func(_ context.Context, _ string) error { return nil },
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(updated) != 2 {
		t.Fatalf("updated waves = %v, want 2 waves", updated)
	}
}
