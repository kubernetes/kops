/*
Copyright 2019 The Kubernetes Authors.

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
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/featureflag"
	"k8s.io/kops/pkg/model/iam"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
	"k8s.io/kops/upup/pkg/fi/cloudup/gcetasks"
	"k8s.io/kops/util/pkg/vfs"
)

// StorageAclBuilder configures storage acls
type StorageAclBuilder struct {
	*GCEModelContext
	Cloud     gce.GCECloud
	Lifecycle fi.Lifecycle
}

var _ fi.CloudupModelBuilder = &StorageAclBuilder{}

// Build creates the tasks that set up storage acls

func (b *StorageAclBuilder) Build(c *fi.CloudupModelBuilderContext) error {
	if featureflag.GoogleCloudBucketACL.Enabled() {
		if b.Cluster.Spec.CloudProvider.GCE.ServiceAccount == "" {
			return fmt.Errorf("featureflag GoogleCloudBucketACL not supported with per-instancegroup GCEServiceAccount")
		}

		klog.Warningf("featureflag GoogleCloudBucketACL is no longer recommended; use per-instancegroup GCEServiceAccounts instead")

		gceDefaultServiceAccount, err := b.Cloud.ServiceAccount()
		if err != nil {
			return fmt.Errorf("error fetching default ServiceAccount: %w", err)
		}

		clusterPath := b.Cluster.Spec.ConfigStore.Base
		p, err := vfs.Context.BuildVfsPath(clusterPath)
		if err != nil {
			return fmt.Errorf("cannot parse cluster path %q: %w", clusterPath, err)
		}

		if p, ok := p.(*vfs.GSPath); ok {
			// It's not ideal that we have to do this at the bucket level,
			// but GCS doesn't seem to have a way to do subtrees (like AWS IAM does)
			// Note this permission only lets us list objects, not read them
			c.AddTask(&gcetasks.StorageBucketAcl{
				Name:      new("serviceaccount-statestore-list"),
				Lifecycle: b.Lifecycle,
				Bucket:    new(p.Bucket()),
				Entity:    new("user-" + gceDefaultServiceAccount),
				Role:      new("READER"),
			})
		}

		klog.Warningf("we need to split control-plane / worker node roles")
		nodeRole, err := iam.BuildNodeRoleSubject(kops.InstanceGroupRoleControlPlane, false)
		if err != nil {
			return err
		}

		writeablePaths, err := iam.WriteableVFSPaths(b.Cluster, nodeRole)
		if err != nil {
			return err
		}

		buckets := sets.NewString()
		for _, p := range writeablePaths {
			gcsPath, ok := p.(*vfs.GSPath)
			if !ok {
				klog.Warningf("unknown path, can't apply IAM policy: %q", p)
				continue
			}

			bucket := gcsPath.Bucket()
			if buckets.Has(bucket) {
				continue
			}
			buckets.Insert(bucket)

			klog.Warningf("adding bucket level write ACL to gs://%s to support etcd backup", bucket)

			c.AddTask(&gcetasks.StorageBucketAcl{
				Name:      new("serviceaccount-backup-readwrite-" + bucket),
				Lifecycle: b.Lifecycle,
				Bucket:    new(bucket),
				Entity:    new("user-" + gceDefaultServiceAccount),
				Role:      new("WRITER"),
			})
		}

		return nil
	}

	if b.Cluster.Spec.CloudProvider.GCE.ServiceAccount != "" {
		// We can't set up per-instancegroup permissions if we're using a cluster-level account
		// Historically, we did not grant the serviceaccount permissions in this case.
		return nil
	}

	// Every control-plane-type instance group shares one service account, so several groups,
	// with different roles, can map to the same email. Grant each service account the
	// permissions of the most privileged role among the groups that use it (the earliest in
	// the canonical order of AllInstanceGroupRoles, where the API server and etcd come before
	// the scheduler and controller-manager). Choosing by map iteration order would make the
	// result vary between runs, and could leave etcd without write access to its backups.
	type serviceAccountRole struct {
		ServiceAccount *gcetasks.ServiceAccount
		Role           kops.InstanceGroupRole
	}
	serviceAccountRoles := make(map[string]serviceAccountRole)
	for _, ig := range b.InstanceGroups {
		serviceAccount := b.LinkToServiceAccount(ig)
		// The IAM subject can only represent a single role; PrimaryRole is also what
		// LinkToServiceAccount uses to choose the service account.
		role := ig.Spec.Role.PrimaryRole()
		email := fi.ValueOf(serviceAccount.Email)
		existing, found := serviceAccountRoles[email]
		if !found || slices.Index(kops.AllInstanceGroupRoles, role) < slices.Index(kops.AllInstanceGroupRoles, existing.Role) {
			serviceAccountRoles[email] = serviceAccountRole{ServiceAccount: serviceAccount, Role: role}
		}
	}

	for _, email := range slices.Sorted(maps.Keys(serviceAccountRoles)) {
		serviceAccountRole := serviceAccountRoles[email]
		role := serviceAccountRole.Role

		nodeRole, err := iam.BuildNodeRoleSubject(role, false)
		if err != nil {
			return err
		}

		buckets := sets.NewString()

		writeablePaths, err := iam.WriteableVFSPaths(b.Cluster, nodeRole)
		if err != nil {
			return err
		}
		for _, p := range writeablePaths {
			gcsPath, ok := p.(*vfs.GSPath)
			if !ok {
				klog.Warningf("unknown path, can't apply IAM policy: %q", p)
				continue
			}

			bucket := gcsPath.Bucket()
			if buckets.Has(bucket) {
				continue
			}
			buckets.Insert(bucket)

			nameForTask := strings.ToLower(string(role))

			klog.Warningf("adding bucket level write IAM for role %q to gs://%s to support etcd backup", role, bucket)

			c.AddTask(&gcetasks.StorageBucketIAM{
				Name:                 new("objectadmin-" + bucket + "-serviceaccount-" + nameForTask),
				Lifecycle:            b.Lifecycle,
				Bucket:               new(bucket),
				MemberServiceAccount: serviceAccountRole.ServiceAccount,
				Role:                 new("roles/storage.objectAdmin"),
			})
		}

		// Add bucket read permissions if we need to read from the bucket
		readablePaths, err := iam.ReadableStatePaths(b.Cluster, nodeRole)
		if err != nil {
			return err
		}
		if len(readablePaths) != 0 {
			p, err := vfs.Context.BuildVfsPath(b.Cluster.Spec.ConfigStore.Base)
			if err != nil {
				return fmt.Errorf("cannot parse VFS path %q: %v", b.Cluster.Spec.ConfigStore.Base, err)
			}

			gcsPath, ok := p.(*vfs.GSPath)
			if !ok {
				klog.Warningf("unknown path, can't apply IAM policy: %q", p)
				continue
			}
			bucket := gcsPath.Bucket()
			if buckets.Has(bucket) {
				// Already marked as writeable; we can skip
				continue
			}
			buckets.Insert(bucket)

			nameForTask := strings.ToLower(string(role))

			klog.Warningf("adding bucket level read IAM to gs://%s for role %q", bucket, role)

			c.AddTask(&gcetasks.StorageBucketIAM{
				Name:                 new("objectviewer-" + bucket + "-serviceaccount-" + nameForTask),
				Lifecycle:            b.Lifecycle,
				Bucket:               new(bucket),
				MemberServiceAccount: serviceAccountRole.ServiceAccount,
				Role:                 new("roles/storage.objectViewer"),
			})
		}
	}

	return nil
}
