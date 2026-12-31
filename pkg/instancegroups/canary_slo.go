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
	"fmt"
	"slices"
	"strings"
)

// SLOGate evaluates cluster health/SLO metrics between rolling-update waves.
// Returning a non-nil error aborts the remaining waves immediately.
type SLOGate func(ctx context.Context, waveName string) error

// CanaryWave represents one ordered batch of instance groups in a canary rollout.
type CanaryWave struct {
	Name           string
	InstanceGroups []string
	Canary         bool
}

// PlanCanaryWaves groups instance group names into deterministic canary-first
// waves: the first sorted group runs alone as a single canary wave, followed by
// the remaining groups. This ensures an SLO regression halts rollout after the
// smallest possible blast radius.
func PlanCanaryWaves(igNames []string, canaryFirst bool) []CanaryWave {
	if len(igNames) == 0 {
		return nil
	}
	sorted := append([]string(nil), igNames...)
	slices.Sort(sorted)
	if !canaryFirst || len(sorted) == 1 {
		return []CanaryWave{{
			Name:           "all",
			InstanceGroups: sorted,
			Canary:         canaryFirst,
		}}
	}
	return []CanaryWave{
		{
			Name:           "canary:" + sorted[0],
			InstanceGroups: []string{sorted[0]},
			Canary:         true,
		},
		{
			Name:           fmt.Sprintf("fleet(%d)", len(sorted)-1),
			InstanceGroups: sorted[1:],
			Canary:         false,
		},
	}
}

// ExecuteCanaryRollout runs updateWave on each planned wave in order and
// evaluates sloGate after every wave. If sloGate returns an error, rollout
// aborts immediately before starting subsequent waves.
func ExecuteCanaryRollout(
	ctx context.Context,
	waves []CanaryWave,
	updateWave func(ctx context.Context, wave CanaryWave) error,
	sloGate SLOGate,
) error {
	for _, w := range waves {
		if err := updateWave(ctx, w); err != nil {
			return fmt.Errorf("rolling-update wave %q failed: %w", w.Name, err)
		}
		if sloGate != nil {
			if err := sloGate(ctx, w.Name); err != nil {
				return fmt.Errorf("SLO gate aborted rollout after wave %q (%s): %w",
					w.Name, strings.Join(w.InstanceGroups, ","), err)
			}
		}
	}
	return nil
}
