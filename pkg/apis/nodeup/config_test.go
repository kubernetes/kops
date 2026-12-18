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

package nodeup

import (
	"reflect"
	"testing"

	"k8s.io/kops/pkg/apis/kops"
)

// TestNewConfigDefaultMachineType verifies that NewConfig populates DefaultMachineType
// for exactly the networking modes whose kubelet maxPods calculation in nodeup falls
// back to it when the IMDS instance-type lookup fails: AmazonVPC and Cilium-ENI.
func TestNewConfigDefaultMachineType(t *testing.T) {
	grid := []struct {
		name       string
		networking kops.NetworkingSpec
		want       string
	}{
		{
			name:       "AmazonVPC",
			networking: kops.NetworkingSpec{AmazonVPC: &kops.AmazonVPCNetworkingSpec{}},
			want:       "m5.large",
		},
		{
			name:       "Cilium with ENI IPAM",
			networking: kops.NetworkingSpec{Cilium: &kops.CiliumNetworkingSpec{IPAM: kops.CiliumIpamEni}},
			want:       "m5.large",
		},
		{
			name:       "Cilium without ENI IPAM",
			networking: kops.NetworkingSpec{Cilium: &kops.CiliumNetworkingSpec{}},
			want:       "",
		},
		{
			name:       "Calico",
			networking: kops.NetworkingSpec{Calico: &kops.CalicoNetworkingSpec{}},
			want:       "",
		},
	}

	for _, tc := range grid {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubernetesVersion: "1.32.0",
					KubeAPIServer:     &kops.KubeAPIServerConfig{},
					Networking:        tc.networking,
				},
			}
			cluster.Name = "test.example.com"

			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:        kops.InstanceGroupRoleNode,
					MachineType: "m5.large,m5.xlarge",
				},
			}

			config, _ := NewConfig(cluster, ig)

			if tc.want == "" {
				if config.DefaultMachineType != nil {
					t.Errorf("DefaultMachineType = %q, want nil", *config.DefaultMachineType)
				}
				return
			}
			if config.DefaultMachineType == nil {
				t.Fatalf("DefaultMachineType = nil, want %q", tc.want)
			}
			if *config.DefaultMachineType != tc.want {
				t.Errorf("DefaultMachineType = %q, want %q", *config.DefaultMachineType, tc.want)
			}
		})
	}
}

func TestNewConfigGVisorWorkerOnly(t *testing.T) {
	ptrToBool := func(v bool) *bool {
		return &v
	}

	newCluster := func(containerd *kops.ContainerdConfig) *kops.Cluster {
		cluster := &kops.Cluster{
			Spec: kops.ClusterSpec{
				Containerd:            containerd,
				KubernetesVersion:     "1.32.0",
				KubeAPIServer:         &kops.KubeAPIServerConfig{},
				KubeControllerManager: &kops.KubeControllerManagerConfig{},
				KubeScheduler:         &kops.KubeSchedulerConfig{},
				Networking:            kops.NetworkingSpec{Calico: &kops.CalicoNetworkingSpec{}},
			},
		}
		cluster.Name = "test.example.com"
		return cluster
	}

	for _, test := range []struct {
		name                string
		role                kops.InstanceGroupRole
		containerd          *kops.ContainerdConfig
		instanceGroupConfig bool
		wantGVisor          bool
	}{
		{
			name:       "cluster config ignored on worker",
			role:       kops.InstanceGroupRoleNode,
			containerd: &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
		},
		{
			name:       "cluster config on control plane",
			role:       kops.InstanceGroupRoleControlPlane,
			containerd: &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
		},
		{
			name:       "cluster config on apiserver",
			role:       kops.InstanceGroupRoleAPIServer,
			containerd: &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
		},
		{
			name:       "cluster config on bastion",
			role:       kops.InstanceGroupRoleBastion,
			containerd: &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
		},
		{
			name:                "instance group config on worker",
			role:                kops.InstanceGroupRoleNode,
			containerd:          &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
			instanceGroupConfig: true,
			wantGVisor:          true,
		},
		{
			name:                "instance group config on control plane",
			role:                kops.InstanceGroupRoleControlPlane,
			containerd:          &kops.ContainerdConfig{GVisor: &kops.GVisorConfig{Enabled: ptrToBool(true)}},
			instanceGroupConfig: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			clusterContainerd := test.containerd
			igContainerd := (*kops.ContainerdConfig)(nil)
			if test.instanceGroupConfig {
				clusterContainerd = nil
				igContainerd = test.containerd
			}
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:       test.role,
					Containerd: igContainerd,
				},
			}

			config, _ := NewConfig(newCluster(clusterContainerd), ig)

			if got := config.GVisor != nil; got != test.wantGVisor {
				t.Errorf("GVisor config presence = %v, want %v", got, test.wantGVisor)
			}
			if config.ContainerdConfig == nil {
				t.Fatalf("ContainerdConfig = nil, want non-nil")
			}
			if got := config.ContainerdConfig.GVisor != nil; got != test.wantGVisor {
				t.Errorf("ContainerdConfig.GVisor presence = %v, want %v", got, test.wantGVisor)
			}
		})
	}
}

func TestNewConfigKataWorkerOnly(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			KubernetesVersion:     "1.32.0",
			KubeAPIServer:         &kops.KubeAPIServerConfig{},
			KubeControllerManager: &kops.KubeControllerManagerConfig{},
			KubeScheduler:         &kops.KubeSchedulerConfig{},
			Networking:            kops.NetworkingSpec{Calico: &kops.CalicoNetworkingSpec{}},
		},
	}
	cluster.Name = "test.example.com"

	worker := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			Role:       kops.InstanceGroupRoleNode,
			Containerd: &kops.ContainerdConfig{Kata: &kops.KataConfig{Enabled: new(true)}},
		},
	}
	cfg, _ := NewConfig(cluster, worker)
	if cfg.Kata == nil || *cfg.Kata.Version != kops.KataDefaultVersion || cfg.Kata.Hypervisor != kops.KataDefaultHypervisor {
		t.Fatalf("unexpected worker Kata config: %+v", cfg.Kata)
	}
	if cfg.ContainerdConfig == nil || cfg.ContainerdConfig.Kata == nil {
		t.Fatalf("expected ContainerdConfig.Kata to be set on worker")
	}

	cp := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			Role:       kops.InstanceGroupRoleControlPlane,
			Containerd: &kops.ContainerdConfig{Kata: &kops.KataConfig{Enabled: new(true)}},
		},
	}
	cpCfg, _ := NewConfig(cluster, cp)
	if cpCfg.Kata != nil || (cpCfg.ContainerdConfig != nil && cpCfg.ContainerdConfig.Kata != nil) {
		t.Fatalf("expected Kata config to be stripped on control plane: %+v", cpCfg.Kata)
	}
}

func TestNewConfigNvidiaInstanceGroupOverrideDoesNotLeak(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			Containerd: &kops.ContainerdConfig{
				NvidiaGPU: &kops.NvidiaGPUConfig{DriverPackage: "nvidia-driver-535-server"},
			},
			KubernetesVersion: "1.32.0",
			KubeAPIServer:     &kops.KubeAPIServerConfig{},
			Networking:        kops.NetworkingSpec{Calico: &kops.CalicoNetworkingSpec{}},
		},
	}
	cluster.Name = "test.example.com"

	override := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			Role: kops.InstanceGroupRoleNode,
			Containerd: &kops.ContainerdConfig{
				NvidiaGPU: &kops.NvidiaGPUConfig{DriverPackage: "nvidia-driver-595-server"},
			},
		},
	}
	plain := &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode}}

	overrideConfig, _ := NewConfig(cluster, override)
	plainConfig, _ := NewConfig(cluster, plain)

	if got := overrideConfig.NvidiaGPU.DriverPackage; got != "nvidia-driver-595-server" {
		t.Errorf("instance group with override: DriverPackage = %q, want %q", got, "nvidia-driver-595-server")
	}
	if got := plainConfig.NvidiaGPU.DriverPackage; got != "nvidia-driver-535-server" {
		t.Errorf("instance group without override: DriverPackage = %q, want %q", got, "nvidia-driver-535-server")
	}
	if got := cluster.Spec.Containerd.NvidiaGPU.DriverPackage; got != "nvidia-driver-535-server" {
		t.Errorf("cluster spec changed: DriverPackage = %q, want %q", got, "nvidia-driver-535-server")
	}
}

// TestNeedsKubeProxy checks that kube-proxy runs on worker nodes and on every instance with a
// kube-apiserver, whatever else it runs, and on dedicated etcd, kube-scheduler and
// kube-controller-manager instances only when a CSI node plugin runs there too.
func TestNeedsKubeProxy(t *testing.T) {
	const sep = kops.RoleSeparator
	enabled, disabled := true, false
	withCSI := &kops.Cluster{Spec: kops.ClusterSpec{CloudProvider: kops.CloudProviderSpec{
		GCE: &kops.GCESpec{PDCSIDriver: &kops.PDCSIDriver{Enabled: &enabled}},
	}}}
	withoutCSI := &kops.Cluster{Spec: kops.ClusterSpec{CloudProvider: kops.CloudProviderSpec{
		GCE: &kops.GCESpec{PDCSIDriver: &kops.PDCSIDriver{Enabled: &disabled}},
	}}}

	grid := []struct {
		role       kops.InstanceGroupRole
		withCSI    bool
		withoutCSI bool
	}{
		{kops.InstanceGroupRoleNode, true, true},
		{kops.InstanceGroupRoleControlPlane, true, true},
		{kops.InstanceGroupRoleAPIServer, true, true},

		{kops.InstanceGroupRoleEtcd, true, false},
		{kops.InstanceGroupRoleScheduler, true, false},
		{kops.InstanceGroupRoleKubeControllerManager, true, false},
		{kops.InstanceGroupRoleScheduler + sep + kops.InstanceGroupRoleKubeControllerManager, true, false},
		{kops.InstanceGroupRoleEtcd + sep + kops.InstanceGroupRoleScheduler + sep + kops.InstanceGroupRoleKubeControllerManager, true, false},

		{kops.InstanceGroupRoleAPIServer + sep + kops.InstanceGroupRoleEtcd, true, true},
		{kops.InstanceGroupRoleAPIServer + sep + kops.InstanceGroupRoleScheduler, true, true},
		{kops.InstanceGroupRoleAPIServer + sep + kops.InstanceGroupRoleKubeControllerManager, true, true},
		{kops.InstanceGroupRoleAPIServer + sep + kops.InstanceGroupRoleEtcd + sep + kops.InstanceGroupRoleScheduler + sep + kops.InstanceGroupRoleKubeControllerManager, true, true},
		// Order within a composite role does not matter.
		{kops.InstanceGroupRoleScheduler + sep + kops.InstanceGroupRoleAPIServer, true, true},
	}

	for _, g := range grid {
		t.Run(string(g.role), func(t *testing.T) {
			ig := &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{Role: g.role}}
			if got := needsKubeProxy(withCSI, ig); got != g.withCSI {
				t.Errorf("with a CSI node plugin: needsKubeProxy(%q) = %v, want %v", g.role, got, g.withCSI)
			}
			if got := needsKubeProxy(withoutCSI, ig); got != g.withoutCSI {
				t.Errorf("without a CSI node plugin: needsKubeProxy(%q) = %v, want %v", g.role, got, g.withoutCSI)
			}
			// buildKubeProxy is what nodeup acts on: no configuration means no kube-proxy.
			if got := buildKubeProxy(withoutCSI, ig) != nil; got != g.withoutCSI {
				t.Errorf("without a CSI node plugin: buildKubeProxy(%q) returned config = %v, want %v", g.role, got, g.withoutCSI)
			}
		})
	}
}

// TestRoleScopedAssetsReachCompositeGroups checks that file assets and hooks scoped to a role
// reach an instance group that carries that role among others, such as the API server beside a
// kube-scheduler, which needs the same audit policy or admission config file as any API server.
func TestRoleScopedAssetsReachCompositeGroups(t *testing.T) {
	const sep = kops.RoleSeparator
	assets := []kops.FileAssetSpec{
		{Name: "apiserver-only", Roles: []kops.InstanceGroupRole{kops.InstanceGroupRoleControlPlane, kops.InstanceGroupRoleAPIServer}},
		{Name: "nodes-only", Roles: []kops.InstanceGroupRole{kops.InstanceGroupRoleNode}},
		{Name: "everywhere"},
	}
	hooks := []kops.HookSpec{
		{Name: "apiserver-hook", Roles: []kops.InstanceGroupRole{kops.InstanceGroupRoleAPIServer}},
		{Name: "node-hook", Roles: []kops.InstanceGroupRole{kops.InstanceGroupRoleNode}},
	}

	grid := []struct {
		role       kops.InstanceGroupRole
		wantAssets []string
		wantHooks  []string
	}{
		{kops.InstanceGroupRoleAPIServer, []string{"apiserver-only", "everywhere"}, []string{"apiserver-hook"}},
		{kops.InstanceGroupRoleAPIServer + sep + kops.InstanceGroupRoleScheduler, []string{"apiserver-only", "everywhere"}, []string{"apiserver-hook"}},
		{kops.InstanceGroupRoleScheduler + sep + kops.InstanceGroupRoleAPIServer, []string{"apiserver-only", "everywhere"}, []string{"apiserver-hook"}},
		{kops.InstanceGroupRoleScheduler, []string{"everywhere"}, nil},
		{kops.InstanceGroupRoleNode, []string{"nodes-only", "everywhere"}, []string{"node-hook"}},
	}

	for _, g := range grid {
		t.Run(string(g.role), func(t *testing.T) {
			var gotAssets []string
			for _, a := range filterFileAssets(assets, g.role) {
				gotAssets = append(gotAssets, a.Name)
			}
			if !reflect.DeepEqual(gotAssets, g.wantAssets) {
				t.Errorf("file assets for %q = %v, want %v", g.role, gotAssets, g.wantAssets)
			}
			var gotHooks []string
			for _, h := range filterHooks(hooks, g.role) {
				gotHooks = append(gotHooks, h.Name)
			}
			if !reflect.DeepEqual(gotHooks, g.wantHooks) {
				t.Errorf("hooks for %q = %v, want %v", g.role, gotHooks, g.wantHooks)
			}
		})
	}
}
