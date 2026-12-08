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

package cloudup

import (
	"fmt"
	"strings"
	"testing"

	gcemock "k8s.io/kops/cloudmock/gce"
	kopsapi "k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/architectures"
)

func buildMinimalNodeInstanceGroup(subnets ...string) *kopsapi.InstanceGroup {
	g := &kopsapi.InstanceGroup{}
	g.ObjectMeta.Name = "nodes"
	g.Spec.Role = kopsapi.InstanceGroupRoleNode
	g.Spec.MinSize = new(int32(1))
	g.Spec.MaxSize = new(int32(1))
	g.Spec.Image = "my-image"
	g.Spec.Subnets = subnets

	return g
}

func buildMinimalMasterInstanceGroup(subnet string) *kopsapi.InstanceGroup {
	g := &kopsapi.InstanceGroup{}
	g.ObjectMeta.Name = "master-" + subnet
	g.Spec.Role = kopsapi.InstanceGroupRoleControlPlane
	g.Spec.MinSize = new(int32(1))
	g.Spec.MaxSize = new(int32(1))
	g.Spec.Image = "my-image"
	g.Spec.Subnets = []string{subnet}

	return g
}

func TestPopulateInstanceGroup_Name_Required(t *testing.T) {
	_, cluster := buildMinimalCluster()
	g := buildMinimalNodeInstanceGroup()
	g.ObjectMeta.Name = ""

	channel := &kopsapi.Channel{}

	expectErrorFromPopulateInstanceGroup(t, cluster, g, channel, "objectMeta.name")
}

func TestPopulateInstanceGroup_Role_Required(t *testing.T) {
	_, cluster := buildMinimalCluster()
	g := buildMinimalNodeInstanceGroup()
	g.Spec.Role = ""

	channel := &kopsapi.Channel{}

	expectErrorFromPopulateInstanceGroup(t, cluster, g, channel, "spec.role")
}

func TestPopulateInstanceGroup_KarpenterMinSize(t *testing.T) {
	cloud, cluster := buildMinimalCluster()
	input := buildMinimalNodeInstanceGroup()
	input.Spec.Manager = kopsapi.InstanceManagerKarpenter
	input.Spec.MinSize = nil

	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, &kopsapi.Channel{})
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if output.Spec.MinSize != nil {
		t.Errorf("expected minSize to be omitted, got %v", output.Spec.MinSize)
	}
}

// TestPopulateInstanceGroup_AddTaintsCollision ensures we handle IGs with a user configured taint that kOps also adds by default
func TestPopulateInstanceGroup_AddTaintsCollision(t *testing.T) {
	_, cluster := buildMinimalCluster()
	input := buildMinimalNodeInstanceGroup()
	input.Spec.Taints = []string{"nvidia.com/gpu:NoSchedule"}
	input.Spec.MachineType = "g4dn.xlarge"
	cluster.Spec.Containerd.NvidiaGPU = &kopsapi.NvidiaGPUConfig{Enabled: new(true)}

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if len(output.Spec.Kubelet.Taints) != 1 {
		t.Errorf("Expected only 1 taint, got %d", len(output.Spec.Taints))
	}
}

// TestPopulateInstanceGroup_AddTaintsCollision3 ensures we handle taints that are configured in multiple parts of the spec and multiple resources.
// This one also adds a second taint that we should see in the final result
func TestPopulateInstanceGroup_AddTaintsCollision3(t *testing.T) {
	taint := "e2etest:NoSchedule"
	taint2 := "e2etest:NoExecute"
	_, cluster := buildMinimalCluster()
	cluster.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		Taints: []string{taint, taint2},
	}
	input := buildMinimalNodeInstanceGroup()
	input.Spec.Taints = []string{taint}
	input.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		Taints: []string{taint},
	}

	channel := &kopsapi.Channel{}
	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if len(output.Spec.Kubelet.Taints) != 2 {
		t.Errorf("Expected 2 taints, got %d", len(output.Spec.Kubelet.Taints))
	}
}

func TestPopulateInstanceGroup_EvictionHard(t *testing.T) {
	_, cluster := buildMinimalCluster()
	cluster.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		EvictionHard: new("memory.available<350Mi"),
	}
	input := buildMinimalNodeInstanceGroup()
	input.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		EvictionHard: new("memory.available<250Mi"),
	}

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if fi.ValueOf(output.Spec.Kubelet.EvictionHard) != "memory.available<250Mi" {
		t.Errorf("Unexpected value %v", fi.ValueOf(output.Spec.Kubelet.EvictionHard))
	}
}

func TestPopulateInstanceGroup_EvictionHard3(t *testing.T) {
	_, cluster := buildMinimalCluster()
	cluster.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		EvictionHard: new("memory.available<350Mi"),
	}
	input := buildMinimalMasterInstanceGroup("us-test-1")

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	// There is no default EvictionHard
	if fi.ValueOf(output.Spec.Kubelet.EvictionHard) != "" {
		t.Errorf("Unexpected value %v", fi.ValueOf(output.Spec.Kubelet.EvictionHard))
	}
}

func TestPopulateInstanceGroup_EvictionHard4(t *testing.T) {
	_, cluster := buildMinimalCluster()
	cluster.Spec.ControlPlaneKubelet = &kopsapi.KubeletConfigSpec{
		EvictionHard: new("memory.available<350Mi"),
	}
	input := buildMinimalMasterInstanceGroup("us-test-1")

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if fi.ValueOf(output.Spec.Kubelet.EvictionHard) != "memory.available<350Mi" {
		t.Errorf("Unexpected value %v", fi.ValueOf(output.Spec.Kubelet.EvictionHard))
	}
}

func TestPopulateInstanceGroup_EvictionHard2(t *testing.T) {
	_, cluster := buildMinimalCluster()
	input := buildMinimalNodeInstanceGroup()
	input.Spec.Kubelet = &kopsapi.KubeletConfigSpec{
		EvictionHard: new("memory.available<250Mi"),
	}

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if fi.ValueOf(output.Spec.Kubelet.EvictionHard) != "memory.available<250Mi" {
		t.Errorf("Unexpected value %v", fi.ValueOf(output.Spec.Kubelet.EvictionHard))
	}
}

func TestPopulateInstanceGroup_AddTaints(t *testing.T) {
	_, cluster := buildMinimalCluster()
	input := buildMinimalNodeInstanceGroup()
	input.Spec.MachineType = "g4dn.xlarge"
	cluster.Spec.Containerd.NvidiaGPU = &kopsapi.NvidiaGPUConfig{Enabled: new(true)}

	channel := &kopsapi.Channel{}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}
	output, err := PopulateInstanceGroupSpec(cluster, input, cloud, channel)
	if err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
	if len(output.Spec.Taints) != 1 {
		t.Errorf("Expected only 1 taint, got %d", len(output.Spec.Taints))
	}
}

func TestPopulateInstanceGroup_GVisorLabelsWorkersOnly(t *testing.T) {
	_, cluster := buildMinimalCluster()

	channel := &kopsapi.Channel{}
	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}

	for _, test := range []struct {
		name      string
		ig        *kopsapi.InstanceGroup
		cluster   *kopsapi.GVisorConfig
		wantLabel bool
	}{
		{
			name:    "cluster config ignored on worker",
			ig:      buildMinimalNodeInstanceGroup(),
			cluster: &kopsapi.GVisorConfig{Enabled: new(true)},
		},
		{
			name: "worker instance group",
			ig: func() *kopsapi.InstanceGroup {
				ig := buildMinimalNodeInstanceGroup()
				ig.Spec.Containerd = &kopsapi.ContainerdConfig{
					GVisor: &kopsapi.GVisorConfig{Enabled: new(true)},
				}
				return ig
			}(),
			wantLabel: true,
		},
		{
			name: "control plane",
			ig:   buildMinimalMasterInstanceGroup("us-test-1"),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster.Spec.Containerd.GVisor = test.cluster
			output, err := PopulateInstanceGroupSpec(cluster, test.ig, cloud, channel)
			if err != nil {
				t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
			}
			gotLabel := output.Spec.NodeLabels["kops.k8s.io/gvisor"] == "1"
			if gotLabel != test.wantLabel {
				t.Errorf("gVisor node label presence = %v, want %v", gotLabel, test.wantLabel)
			}
		})
	}
}

func expectErrorFromPopulateInstanceGroup(t *testing.T, cluster *kopsapi.Cluster, g *kopsapi.InstanceGroup, channel *kopsapi.Channel, message string) {
	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}

	_, err = PopulateInstanceGroupSpec(cluster, g, cloud, channel)
	if err == nil {
		t.Fatalf("Expected error from PopulateInstanceGroup")
	}
	actualMessage := fmt.Sprintf("%v", err)
	if !strings.Contains(actualMessage, message) {
		t.Fatalf("Expected error %q, got %q", message, actualMessage)
	}
}

func TestPopulateInstanceGroup_MachineTypeArchitectures(t *testing.T) {
	_, cluster := buildMinimalCluster()
	g := buildMinimalNodeInstanceGroup()
	g.Spec.Image = ""
	g.Spec.MachineType = "m5.large"
	g.Spec.MixedInstancesPolicy = &kopsapi.MixedInstancesPolicySpec{Instances: []string{"m5.large", "m6g.xlarge"}}

	channel := &kopsapi.Channel{}

	expectErrorFromPopulateInstanceGroup(t, cluster, g, channel, `unable to determine machine architecture for InstanceGroup "nodes": machine types "m5.large" and "m6g.xlarge" have different architectures (amd64 and arm64)`)
}

// TestPopulateInstanceGroup_MachineTypeArchitecturesWithImage ensures the machine types are only compared
// when the image is selected from them. An image that is set is checked against them in validation.
func TestPopulateInstanceGroup_MachineTypeArchitecturesWithImage(t *testing.T) {
	cloud, cluster := buildMinimalCluster()
	g := buildMinimalNodeInstanceGroup()
	g.Spec.MachineType = "m5.large"
	g.Spec.MixedInstancesPolicy = &kopsapi.MixedInstancesPolicySpec{Instances: []string{"m5.large", "m6g.xlarge"}}

	if _, err := PopulateInstanceGroupSpec(cluster, g, cloud, &kopsapi.Channel{}); err != nil {
		t.Fatalf("error from PopulateInstanceGroupSpec: %v", err)
	}
}

func TestMachineArchitecture(t *testing.T) {
	tests := []struct {
		machineType string
		arch        architectures.Architecture
		err         error
	}{
		{
			machineType: "t2.micro",
			arch:        architectures.ArchitectureAmd64,
			err:         nil,
		},
		{
			machineType: "t3.micro",
			arch:        architectures.ArchitectureAmd64,
			err:         nil,
		},
		{
			machineType: "a1.large",
			arch:        architectures.ArchitectureArm64,
			err:         nil,
		},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%s-%s", test.machineType, test.arch), func(t *testing.T) {
			_, cluster := buildMinimalCluster()
			cloud, err := BuildCloud(cluster)
			if err != nil {
				t.Fatalf("error from BuildCloud: %v", err)
			}

			arch, err := MachineArchitecture(cloud, test.machineType)
			if err != test.err {
				t.Errorf("actual error %q differs from expected error %q", err, test.err)
				return
			}

			if arch != test.arch {
				t.Errorf("actual architecture %q differs from expected architecture %q", arch, test.arch)
				return
			}
		})
	}
}

func TestMachineArchitectureGCE(t *testing.T) {
	tests := []struct {
		machineType string
		arch        architectures.Architecture
	}{
		{
			machineType: "",
			arch:        architectures.ArchitectureAmd64,
		},
		{
			machineType: "e2-medium",
			arch:        architectures.ArchitectureAmd64,
		},
		{
			machineType: "t2a-standard-4",
			arch:        architectures.ArchitectureArm64,
		},
		{
			machineType: "c4a-highmem-96-metal",
			arch:        architectures.ArchitectureArm64,
		},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%s-%s", test.machineType, test.arch), func(t *testing.T) {
			cloud := gcemock.InstallMockGCECloud("us-test1", "testproject")

			arch, err := MachineArchitecture(cloud, test.machineType)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if arch != test.arch {
				t.Errorf("actual architecture %q differs from expected architecture %q", arch, test.arch)
			}
		})
	}
}

func TestInstanceGroupArchitecture(t *testing.T) {
	tests := []struct {
		name          string
		machineType   string
		instances     []string
		arch          architectures.Architecture
		expectedError string
	}{
		{
			name:        "single",
			machineType: "a1.large",
			arch:        architectures.ArchitectureArm64,
		},
		{
			name:        "same architecture",
			machineType: "m5.large",
			instances:   []string{"m5.large", "c5.large", "t2.medium"},
			arch:        architectures.ArchitectureAmd64,
		},
		{
			name:        "comma-separated and empty entries",
			machineType: "a1.large",
			instances:   []string{"a1.large,m6g.xlarge", ""},
			arch:        architectures.ArchitectureArm64,
		},
		{
			name:      "no machine type",
			instances: []string{"m6g.xlarge", "t2.invalidType"},
			arch:      architectures.ArchitectureAmd64,
		},
		{
			name:          "different architecture",
			machineType:   "m5.large",
			instances:     []string{"m5.large", "m6g.xlarge"},
			expectedError: `machine types "m5.large" and "m6g.xlarge" have different architectures (amd64 and arm64)`,
		},
		{
			name:          "different architecture in a comma-separated entry",
			machineType:   "m6g.xlarge",
			instances:     []string{"m6g.xlarge,m5.large"},
			expectedError: `machine types "m6g.xlarge" and "m5.large" have different architectures (arm64 and amd64)`,
		},
		{
			name:          "unknown machine type",
			machineType:   "m5.large",
			instances:     []string{"t2.invalidType"},
			expectedError: `invalid instance type "t2.invalidType" specified`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, cluster := buildMinimalCluster()
			cloud, err := BuildCloud(cluster)
			if err != nil {
				t.Fatalf("error from BuildCloud: %v", err)
			}

			ig := &kopsapi.InstanceGroup{}
			ig.Spec.MachineType = test.machineType
			if test.instances != nil {
				ig.Spec.MixedInstancesPolicy = &kopsapi.MixedInstancesPolicySpec{Instances: test.instances}
			}

			arch, err := instanceGroupArchitecture(cloud, ig)
			if test.expectedError != "" {
				if err == nil || !strings.Contains(err.Error(), test.expectedError) {
					t.Fatalf("expected error containing %q, got %v", test.expectedError, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if arch != test.arch {
				t.Errorf("actual architecture %q differs from expected architecture %q", arch, test.arch)
			}
		})
	}
}
