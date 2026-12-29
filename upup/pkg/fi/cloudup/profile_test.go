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

package cloudup

import (
	"testing"

	api "k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi"
)

func TestApplyProfileOptions_Production(t *testing.T) {
	opt := &NewClusterOptions{Profile: ClusterProfileProduction}
	if err := ApplyProfileOptions(opt); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opt.Topology != api.TopologyPrivate {
		t.Errorf("Topology = %q, want %q", opt.Topology, api.TopologyPrivate)
	}
	if opt.Networking != "cilium" {
		t.Errorf("Networking = %q, want cilium", opt.Networking)
	}
	if opt.Authorization != "RBAC" {
		t.Errorf("Authorization = %q, want RBAC", opt.Authorization)
	}
	if !fi.ValueOf(opt.EncryptEtcdStorage) {
		t.Errorf("EncryptEtcdStorage = false, want true")
	}
}

func TestApplyProfileOptions_PreservesExplicitOverrides(t *testing.T) {
	opt := &NewClusterOptions{
		Profile:            ClusterProfileProduction,
		Topology:           api.TopologyPublic,
		Networking:         "calico",
		EncryptEtcdStorage: fi.PtrTo(false),
	}
	if err := ApplyProfileOptions(opt); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opt.Topology != api.TopologyPublic {
		t.Errorf("Topology overridden: got %q, want %q", opt.Topology, api.TopologyPublic)
	}
	if opt.Networking != "calico" {
		t.Errorf("Networking overridden: got %q, want calico", opt.Networking)
	}
	if fi.ValueOf(opt.EncryptEtcdStorage) {
		t.Errorf("EncryptEtcdStorage overridden: got true, want false")
	}
}

func TestApplyProfileOptions_Unknown(t *testing.T) {
	opt := &NewClusterOptions{Profile: "invalid"}
	if err := ApplyProfileOptions(opt); err == nil {
		t.Fatalf("expected error for unknown profile")
	}
}

func TestApplyProfileClusterSpec_Production(t *testing.T) {
	cluster := &api.Cluster{
		Spec: api.ClusterSpec{
			Networking: api.NetworkingSpec{
				Cilium: &api.CiliumNetworkingSpec{},
			},
		},
	}
	if err := ApplyProfileClusterSpec(ClusterProfileProduction, cluster); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cluster.Spec.KubeAPIServer == nil || fi.ValueOf(cluster.Spec.KubeAPIServer.AnonymousAuth) {
		t.Errorf("KubeAPIServer.AnonymousAuth should default to false")
	}
	if cluster.Spec.Kubelet == nil || fi.ValueOf(cluster.Spec.Kubelet.AnonymousAuth) {
		t.Errorf("Kubelet.AnonymousAuth should default to false")
	}
	if cluster.Spec.NodeProblemDetector == nil || !fi.ValueOf(cluster.Spec.NodeProblemDetector.Enabled) {
		t.Errorf("NodeProblemDetector.Enabled should default to true")
	}
	if !fi.ValueOf(cluster.Spec.Networking.Cilium.EnableBPFMasquerade) {
		t.Errorf("Cilium.EnableBPFMasquerade should default to true")
	}
}
