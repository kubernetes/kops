/*
Copyright The Kubernetes Authors.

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

package model

import (
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/architectures"
)

func TestKataBuilderBuild(t *testing.T) {
	assets := fi.NewAssetStore(t.TempDir())
	assets.AddForTest("kata-static-4.4.0-amd64.tar.zst", "https://example.com/kata-static-4.4.0-amd64.tar.zst", "dummy")

	tests := []struct {
		name      string
		role      kops.InstanceGroupRole
		kata      *kops.KataConfig
		wantTasks []string
	}{
		{
			name: "unset",
			role: kops.InstanceGroupRoleNode,
		},
		{
			name: "disabled",
			role: kops.InstanceGroupRoleNode,
			kata: &kops.KataConfig{Enabled: new(false)},
		},
		{
			name: "enabled control plane",
			role: kops.InstanceGroupRoleControlPlane,
			kata: &kops.KataConfig{Enabled: new(true)},
		},
		{
			name:      "enabled worker",
			role:      kops.InstanceGroupRoleNode,
			kata:      &kops.KataConfig{Enabled: new(true)},
			wantTasks: []string{"ExtractArchive/kata-static-4.4.0-amd64.tar.zst", "File/" + kataModulesLoadPath},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := &fi.NodeupModelBuilderContext{
				Tasks: make(map[string]fi.NodeupTask),
			}
			builder := &KataBuilder{
				NodeupModelContext: &NodeupModelContext{
					Architecture: architectures.ArchitectureAmd64,
					Assets:       assets,
					BootConfig:   &nodeup.BootConfig{InstanceGroupRole: test.role},
					NodeupConfig: &nodeup.Config{Kata: test.kata},
				},
			}
			if err := builder.Build(ctx); err != nil {
				t.Fatalf("Build returned error: %v", err)
			}
			if len(ctx.Tasks) != len(test.wantTasks) {
				t.Fatalf("got %d tasks, want %d: %v", len(ctx.Tasks), len(test.wantTasks), ctx.Tasks)
			}
			for _, key := range test.wantTasks {
				if _, ok := ctx.Tasks[key]; !ok {
					t.Errorf("missing task %q", key)
				}
			}
		})
	}
}
