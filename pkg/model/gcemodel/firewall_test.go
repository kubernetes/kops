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

// cniAllowances are the protocols and ports that only some CNIs need.
var cniAllowances = []string{"ipip", "tcp:179", "tcp:4240", "udp:6081", "udp:8285", "udp:8472"}

func TestFirewallCNIAllowances(t *testing.T) {
	// Traffic between nodes, and from the control plane, is allowed on all UDP ports.
	allProtocolRules := []string{"node-to-node", "master-to-master", "master-to-node"}

	grid := []struct {
		name       string
		networking kops.NetworkingSpec
		// allProtocols is what the rules allowing all protocols are expected to add for the CNI.
		allProtocols []string
		// nodeToMaster is what the node-to-master rule is expected to add for the CNI.
		nodeToMaster []string
	}{
		{
			name:         "calico",
			networking:   kops.NetworkingSpec{Calico: &kops.CalicoNetworkingSpec{}},
			allProtocols: []string{"ipip"},
			nodeToMaster: []string{"ipip", "tcp:179"},
		},
		{
			name:         "kube-router",
			networking:   kops.NetworkingSpec{KubeRouter: &kops.KuberouterNetworkingSpec{}},
			allProtocols: []string{"ipip"},
			nodeToMaster: []string{"ipip", "tcp:179"},
		},
		{
			name:         "flannel vxlan",
			networking:   kops.NetworkingSpec{Flannel: &kops.FlannelNetworkingSpec{Backend: "vxlan"}},
			nodeToMaster: []string{"udp:8472"},
		},
		{
			name:         "flannel udp",
			networking:   kops.NetworkingSpec{Flannel: &kops.FlannelNetworkingSpec{Backend: "udp"}},
			nodeToMaster: []string{"udp:8285"},
		},
		{
			name:         "cilium vxlan",
			networking:   kops.NetworkingSpec{Cilium: &kops.CiliumNetworkingSpec{Tunnel: "vxlan"}},
			nodeToMaster: []string{"tcp:4240", "udp:8472"},
		},
		{
			name:         "cilium geneve",
			networking:   kops.NetworkingSpec{Cilium: &kops.CiliumNetworkingSpec{Tunnel: "geneve"}},
			nodeToMaster: []string{"tcp:4240", "udp:6081"},
		},
		{
			name:         "cilium without tunnel",
			networking:   kops.NetworkingSpec{Cilium: &kops.CiliumNetworkingSpec{Tunnel: "disabled"}},
			nodeToMaster: []string{"tcp:4240"},
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			cluster := testutils.BuildMinimalClusterGCE("minimal-gce.example.com", "testproject")
			g.networking.Subnets = cluster.Spec.Networking.Subnets
			cluster.Spec.Networking = g.networking

			b := &FirewallModelBuilder{
				GCEModelContext: &GCEModelContext{
					KopsModelContext: &model.KopsModelContext{
						IAMModelContext: iam.IAMModelContext{Cluster: cluster},
					},
				},
				Lifecycle: fi.LifecycleSync,
			}
			c := &fi.CloudupModelBuilderContext{Tasks: make(map[string]fi.CloudupTask)}
			if err := b.Build(c); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			for _, rule := range allProtocolRules {
				assertCNIAllowances(t, b, c, rule, g.allProtocols)
			}
			assertCNIAllowances(t, b, c, "node-to-master", g.nodeToMaster)
		})
	}
}

// assertCNIAllowances checks that a firewall rule allows the expected CNI protocols and ports,
// and none of the other ones.
func assertCNIAllowances(t *testing.T, b *FirewallModelBuilder, c *fi.CloudupModelBuilderContext, rule string, expected []string) {
	t.Helper()
	task, ok := c.Tasks["FirewallRule/"+b.NameForFirewallRule(rule)].(*gcetasks.FirewallRule)
	if !ok {
		t.Fatalf("firewall rule %q not found", rule)
	}
	var actual []string
	for _, allowance := range cniAllowances {
		if task.Allowed.Has(allowance) {
			actual = append(actual, allowance)
		}
	}
	if len(actual) != len(expected) || !task.Allowed.HasAll(expected...) {
		t.Errorf("firewall rule %q allows %v, expected %v", rule, actual, expected)
	}
}
