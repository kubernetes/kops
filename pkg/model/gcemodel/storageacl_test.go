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
	"slices"
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/pkg/model/iam"
	"k8s.io/kops/pkg/testutils"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gcetasks"
)

// TestStorageAclSharedControlPlaneServiceAccount checks the bucket permissions of the service
// account that every control-plane-type instance group shares, when the groups carry different
// and composite roles. The account must get the permissions of the most privileged role among
// them, including write access to the etcd backup store, whatever the order of the groups, and
// composite roles must not be rejected.
func TestStorageAclSharedControlPlaneServiceAccount(t *testing.T) {
	const backupBucket = "backups-bucket"

	instanceGroups := []*kops.InstanceGroup{
		newInstanceGroup("scheduler", kops.InstanceGroupRoleAPIServer+kops.RoleSeparator+kops.InstanceGroupRoleScheduler),
		newInstanceGroup("kcm", kops.InstanceGroupRoleKubeControllerManager),
		newInstanceGroup("etcd", kops.InstanceGroupRoleEtcd),
		newInstanceGroup("nodes", kops.InstanceGroupRoleNode),
	}

	for i := range instanceGroups {
		// Rotate the order so that every group comes first once.
		rotated := append(slices.Clone(instanceGroups[i:]), instanceGroups[:i]...)

		cluster := testutils.BuildMinimalClusterGCE("minimal-gce.example.com", "testproject")
		cluster.Spec.ConfigStore.Base = "gs://state-bucket/minimal-gce.example.com"
		for j := range cluster.Spec.EtcdClusters {
			cluster.Spec.EtcdClusters[j].Backups = &kops.EtcdBackupSpec{
				BackupStore: "gs://" + backupBucket + "/" + cluster.Spec.EtcdClusters[j].Name,
			}
		}

		b := &StorageAclBuilder{
			GCEModelContext: &GCEModelContext{
				ProjectID: "testproject",
				KopsModelContext: &model.KopsModelContext{
					IAMModelContext:   iam.IAMModelContext{Cluster: cluster},
					AllInstanceGroups: rotated,
					InstanceGroups:    rotated,
				},
			},
			Lifecycle: fi.LifecycleSync,
		}
		c := &fi.CloudupModelBuilderContext{Tasks: make(map[string]fi.CloudupTask)}
		if err := b.Build(c); err != nil {
			t.Fatalf("order %d: unexpected error: %v", i, err)
		}

		var writers []string
		for _, task := range c.Tasks {
			bucketIAM, ok := task.(*gcetasks.StorageBucketIAM)
			if !ok || fi.ValueOf(bucketIAM.Bucket) != backupBucket || fi.ValueOf(bucketIAM.Role) != "roles/storage.objectAdmin" {
				continue
			}
			writers = append(writers, fi.ValueOf(bucketIAM.Name))
		}
		want := []string{"objectadmin-" + backupBucket + "-serviceaccount-apiserver"}
		if !slices.Equal(writers, want) {
			t.Errorf("order %d: backup store writers %v, want %v", i, writers, want)
		}
	}
}
