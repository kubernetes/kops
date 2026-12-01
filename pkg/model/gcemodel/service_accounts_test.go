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

package gcemodel

import (
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/pkg/model/iam"
	"k8s.io/kops/pkg/testutils"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gcetasks"
)

// TestServiceAccountsSharedControlPlaneRole checks that the service account every
// control-plane-type instance group shares gets the control-plane project role whichever group
// comes first. Instance groups are processed in name order, so an etcd-only group named
// "etcd-..." comes before the API server groups.
func TestServiceAccountsSharedControlPlaneRole(t *testing.T) {
	for _, first := range []kops.InstanceGroupRole{
		kops.InstanceGroupRoleEtcd,
		kops.InstanceGroupRoleScheduler,
		kops.InstanceGroupRoleKubeControllerManager,
		kops.InstanceGroupRoleAPIServer + kops.RoleSeparator + kops.InstanceGroupRoleScheduler,
	} {
		t.Run(string(first), func(t *testing.T) {
			cluster := testutils.BuildMinimalClusterGCE("minimal-gce.example.com", "testproject")
			instanceGroups := []*kops.InstanceGroup{
				newInstanceGroup("a-first", first),
				newInstanceGroup("b-apiserver", kops.InstanceGroupRoleAPIServer),
				newInstanceGroup("nodes", kops.InstanceGroupRoleNode),
			}

			b := &ServiceAccountsBuilder{
				GCEModelContext: &GCEModelContext{
					ProjectID: "testproject",
					KopsModelContext: &model.KopsModelContext{
						IAMModelContext:   iam.IAMModelContext{Cluster: cluster},
						AllInstanceGroups: instanceGroups,
						InstanceGroups:    instanceGroups,
					},
				},
				Lifecycle: fi.LifecycleSync,
			}
			c := &fi.CloudupModelBuilderContext{Tasks: make(map[string]fi.CloudupTask)}
			if err := b.Build(c); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			binding, ok := c.Tasks["ProjectIAMBinding/serviceaccount-control-plane"].(*gcetasks.ProjectIAMBinding)
			if !ok {
				t.Fatalf("control-plane service account has no project IAM binding; tasks: %v", keys(c.Tasks))
			}
			if got := fi.ValueOf(binding.Role); got != "roles/container.serviceAgent" {
				t.Errorf("control-plane service account bound to %q, want roles/container.serviceAgent", got)
			}
		})
	}
}

func keys(tasks map[string]fi.CloudupTask) []string {
	var out []string
	for k := range tasks {
		out = append(out, k)
	}
	return out
}
