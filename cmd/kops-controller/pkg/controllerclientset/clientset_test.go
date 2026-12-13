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

package controllerclientset

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/util/pkg/vfs"
)

func TestClientsetClusterMismatchReturnsErrorsInsteadOfFatal(t *testing.T) {
	vfsContext := vfs.NewVFSContext()
	vfsContext.ResetMemfsContext(true)
	base, err := vfsContext.BuildVfsPath("memfs://clusters/good.example.com")
	if err != nil {
		t.Fatalf("BuildVfsPath: %v", err)
	}
	cs, err := New(vfsContext, base, "good.example.com", nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	wrongCluster := &kops.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "other.example.com"}}
	ctx := context.Background()

	if _, err := cs.GetCluster(ctx, "other.example.com"); err == nil {
		t.Fatalf("expected error from GetCluster on wrong cluster")
	}
	if _, err := cs.InstanceGroupsFor(wrongCluster).Get(ctx, "nodes", metav1.GetOptions{}); err == nil {
		t.Fatalf("expected error from InstanceGroupsFor.Get on wrong cluster")
	}
	if _, err := cs.InstanceGroupsFor(nil).List(ctx, metav1.ListOptions{}); err == nil {
		t.Fatalf("expected error from InstanceGroupsFor(nil).List")
	}
	if _, err := cs.AddonsFor(wrongCluster).List(ctx); err == nil {
		t.Fatalf("expected error from AddonsFor.List on wrong cluster")
	}
	if _, err := cs.SecretStore(wrongCluster); err == nil {
		t.Fatalf("expected error from SecretStore on wrong cluster")
	}
	if _, err := cs.KeyStore(wrongCluster); err == nil {
		t.Fatalf("expected error from KeyStore on wrong cluster")
	}
	if _, err := cs.SSHCredentialStore(wrongCluster); err == nil {
		t.Fatalf("expected error from SSHCredentialStore on wrong cluster")
	}
}
