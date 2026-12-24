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
	"reflect"
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
)

func TestEtcHostsBuilder(t *testing.T) {
	const (
		clusterName = "minimal.example.com"
		configBase  = "memfs://tests/minimal.example.com"
	)
	etcdManifest := func(etcdCluster, instanceGroup string) string {
		return configBase + "/manifests/etcd/" + etcdCluster + "-" + instanceGroup + ".yaml"
	}

	grid := []struct {
		name          string
		role          kops.InstanceGroupRole
		instanceGroup string
		usesNoneDNS   bool
		etcdClusters  []string
		etcdManifests []string
		apiServerIPs  []string
		etcdIPs       []string
		expected      []nodetasks.HostRecord
	}{
		{
			name:          "control plane without DNS resolves its etcd client names locally",
			role:          kops.InstanceGroupRoleControlPlane,
			instanceGroup: "control-plane-a",
			usesNoneDNS:   true,
			etcdClusters:  []string{"main", "events"},
			etcdManifests: []string{etcdManifest("main", "control-plane-a"), etcdManifest("events", "control-plane-a")},
			expected: []nodetasks.HostRecord{
				{Hostname: "api.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "events.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
			},
		},
		{
			name:          "control plane with DNS leaves the etcd client names to dns-controller",
			role:          kops.InstanceGroupRoleControlPlane,
			instanceGroup: "control-plane-a",
			usesNoneDNS:   false,
			etcdClusters:  []string{"main", "events"},
			etcdManifests: []string{etcdManifest("main", "control-plane-a"), etcdManifest("events", "control-plane-a")},
			expected:      nil,
		},
		{
			name:          "dedicated etcd instance without DNS resolves only the clusters it is a member of",
			role:          kops.InstanceGroupRoleEtcd,
			instanceGroup: "etcd-a",
			usesNoneDNS:   true,
			etcdClusters:  []string{"main", "events"},
			// Members of "events" run on another instance group, so cloudup passes only the
			// "main" manifest to this one.
			etcdManifests: []string{etcdManifest("main", "etcd-a")},
			expected: []nodetasks.HostRecord{
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
			},
		},
		{
			name:          "etcd cluster names sharing a prefix are matched by full manifest name",
			role:          kops.InstanceGroupRoleEtcd,
			instanceGroup: "etcd-a",
			usesNoneDNS:   true,
			etcdClusters:  []string{"main", "main-b"},
			// "main-b-etcd-a.yaml" starts with "main-" but is the manifest of "main-b" only.
			etcdManifests: []string{etcdManifest("main-b", "etcd-a")},
			expected: []nodetasks.HostRecord{
				{Hostname: "main-b.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
			},
		},
		{
			name:          "API server instance without DNS resolves api.internal locally and etcd via load balancer",
			role:          kops.InstanceGroupRoleAPIServer,
			instanceGroup: "apiserver-a",
			usesNoneDNS:   true,
			etcdClusters:  []string{"main", "events", "leases"},
			etcdIPs:       []string{"10.0.0.2"},
			expected: []nodetasks.HostRecord{
				{Hostname: "api.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
				{Hostname: "events.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
				{Hostname: "leases.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
			},
		},
		{
			name:          "composite API server and scheduler instance without DNS resolves api.internal locally",
			role:          kops.InstanceGroupRoleAPIServer + "," + kops.InstanceGroupRoleScheduler,
			instanceGroup: "scheduler-a",
			usesNoneDNS:   true,
			etcdIPs:       []string{"10.0.0.2"},
			expected: []nodetasks.HostRecord{
				{Hostname: "api.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
				{Hostname: "events.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
			},
		},
		{
			name:          "API server and etcd instance without DNS resolves api.internal and etcd client names locally",
			role:          kops.InstanceGroupRoleAPIServer + "," + kops.InstanceGroupRoleEtcd,
			instanceGroup: "apiserver-etcd-a",
			usesNoneDNS:   true,
			etcdClusters:  []string{"main", "events"},
			etcdManifests: []string{etcdManifest("main", "apiserver-etcd-a"), etcdManifest("events", "apiserver-etcd-a")},
			etcdIPs:       []string{"10.0.0.2"},
			// The load balancer records come first and the loopback records replace them when
			// /etc/hosts is written.
			expected: []nodetasks.HostRecord{
				{Hostname: "api.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
				{Hostname: "events.etcd.internal." + clusterName, Addresses: []string{"10.0.0.2"}},
				{Hostname: "main.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
				{Hostname: "events.etcd.internal." + clusterName, Addresses: []string{"127.0.0.1"}},
			},
		},
		{
			name:          "worker without DNS gets no etcd client names",
			role:          kops.InstanceGroupRoleNode,
			instanceGroup: "nodes-a",
			usesNoneDNS:   true,
			apiServerIPs:  []string{"10.0.0.3"},
			expected: []nodetasks.HostRecord{
				{Hostname: "api.internal." + clusterName, Addresses: []string{"10.0.0.3"}},
				{Hostname: "kops-controller.internal." + clusterName, Addresses: []string{"10.0.0.3"}},
			},
		},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			b := &EtcHostsBuilder{
				NodeupModelContext: &NodeupModelContext{
					BootConfig: &nodeup.BootConfig{
						ClusterName:       clusterName,
						InstanceGroupName: g.instanceGroup,
						InstanceGroupRole: g.role,
						APIServerIPs:      g.apiServerIPs,
						EtcdIPs:           g.etcdIPs,
					},
					NodeupConfig: &nodeup.Config{
						ClusterName:      clusterName,
						APIServerConfig:  &nodeup.APIServerConfig{},
						EtcdClusterNames: g.etcdClusters,
						EtcdManifests:    g.etcdManifests,
					},
					IsMaster:     g.role.HasControlPlane(),
					HasAPIServer: g.role.HasControlPlane() || g.role.HasAPIServer(),
					usesNoneDNS:  g.usesNoneDNS,
				},
			}
			ctx := &fi.NodeupModelBuilderContext{
				Tasks: map[string]fi.NodeupTask{},
			}
			if err := b.Build(ctx); err != nil {
				t.Fatalf("unexpected error from Build(): %v", err)
			}

			var actual []nodetasks.HostRecord
			for _, task := range ctx.Tasks {
				hostsTask, ok := task.(*nodetasks.UpdateEtcHostsTask)
				if !ok {
					t.Fatalf("unexpected task %T", task)
				}
				actual = append(actual, hostsTask.Records...)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("unexpected host records\nexpected: %+v\nactual:   %+v", g.expected, actual)
			}
		})
	}
}
