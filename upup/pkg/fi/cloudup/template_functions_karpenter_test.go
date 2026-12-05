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
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi"
	"sigs.k8s.io/yaml"
)

func TestKarpenterNodePoolStaticCapacity(t *testing.T) {
	tf := &TemplateFunctions{}
	tf.Cluster = &kops.Cluster{}
	tf.Cluster.Spec.CloudProvider.AWS = &kops.AWSSpec{}

	grid := []struct {
		desc        string
		minSize     *int32
		maxSize     *int32
		hasReplicas bool
		limitsNodes string
	}{
		{
			desc: "dynamic",
		},
		{
			desc:        "static",
			minSize:     new(int32(4)),
			hasReplicas: true,
		},
		{
			desc:        "dynamic with maxSize",
			maxSize:     new(int32(10)),
			limitsNodes: "10",
		},
		{
			desc:        "static with maxSize",
			minSize:     new(int32(4)),
			maxSize:     new(int32(10)),
			hasReplicas: true,
			limitsNodes: "10",
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleNode,
					MinSize: g.minSize,
					MaxSize: g.maxSize,
				},
			}
			ig.Name = "nodes"

			rendered, err := tf.KarpenterNodePool(ig)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			hasReplicas := strings.Contains(rendered, "\n  replicas: 4\n")
			if hasReplicas != g.hasReplicas {
				t.Errorf("expected replicas present=%t, got:\n%s", g.hasReplicas, rendered)
			}
			hasLimits := strings.Contains(rendered, "\n  limits:\n    nodes: \""+g.limitsNodes+"\"\n")
			if hasLimits != (g.limitsNodes != "") {
				t.Errorf("expected limits.nodes=%q present=%t, got:\n%s", g.limitsNodes, g.limitsNodes != "", rendered)
			}
		})
	}
}

func TestKarpenterNodePoolProvider(t *testing.T) {
	grid := []struct {
		desc          string
		cloudProvider kops.CloudProviderSpec
		expectedError string
	}{
		{
			desc:          "aws",
			cloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
		},
		{
			desc:          "gce",
			cloudProvider: kops.CloudProviderSpec{GCE: &kops.GCESpec{}},
			expectedError: `Karpenter NodePool is not supported for cloud provider "gce"`,
		},
		{
			desc:          "unspecified",
			expectedError: `Karpenter NodePool is not supported for cloud provider ""`,
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{}
			tf.Cluster.Spec.CloudProvider = g.cloudProvider
			ig := &kops.InstanceGroup{}
			ig.Name = "nodes"
			ig.Spec.Role = kops.InstanceGroupRoleNode

			rendered, err := tf.KarpenterNodePool(ig)
			if g.expectedError != "" {
				if err == nil || err.Error() != g.expectedError {
					t.Errorf("expected error %q, got %v", g.expectedError, err)
				}
				if rendered != "" {
					t.Errorf("expected no rendered resource, got:\n%s", rendered)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var nodePool karpenterNodePool
			if err := yaml.Unmarshal([]byte(rendered), &nodePool); err != nil {
				t.Fatalf("unmarshaling NodePool: %v", err)
			}
			expected := karpenterNodeClassRef{Group: "karpenter.k8s.aws", Kind: "EC2NodeClass", Name: ig.Name}
			if actual := nodePool.Spec.Template.Spec.NodeClassRef; actual != expected {
				t.Errorf("expected NodeClass reference %#v, got %#v", expected, actual)
			}
		})
	}
}

func TestBuildKarpenterAMITerms(t *testing.T) {
	grid := []struct {
		image    string
		expected []karpenterAMITerm
		error    bool
	}{
		{
			image:    "ami-0123456789abcdef0",
			expected: []karpenterAMITerm{{ID: "ami-0123456789abcdef0"}},
		},
		{
			image:    "ssm:/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id",
			expected: []karpenterAMITerm{{SSMParameter: "/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id"}},
		},
		{
			image:    "kops-node-image",
			expected: []karpenterAMITerm{{Name: "kops-node-image", Owner: "self"}},
		},
		{
			image:    "ubuntu/images/hvm-ssd/ubuntu-noble-24.04-amd64-server-*",
			expected: []karpenterAMITerm{{Owner: "099720109477", Name: "images/hvm-ssd/ubuntu-noble-24.04-amd64-server-*"}},
		},
		{
			image:    "rocky/Rocky-9-EC2-Base-*",
			expected: []karpenterAMITerm{{Owner: "792107900819", Name: "Rocky-9-EC2-Base-*"}},
		},
		{
			image:    "rockylinux/Rocky-9-EC2-Base-*",
			expected: []karpenterAMITerm{{Owner: "792107900819", Name: "Rocky-9-EC2-Base-*"}},
		},
		{
			image:    "debian/debian-12-amd64-*",
			expected: []karpenterAMITerm{{Owner: "136693071363", Name: "debian-12-amd64-*"}},
		},
		{
			image:    "flatcar/Flatcar-stable-*",
			expected: []karpenterAMITerm{{Owner: "075585003325", Name: "Flatcar-stable-*"}},
		},
		{
			image:    "redhat/RHEL-9.4-*",
			expected: []karpenterAMITerm{{Owner: "309956199498", Name: "RHEL-9.4-*"}},
		},
		{
			image:    "amazon/al2023-ami-*",
			expected: []karpenterAMITerm{{Owner: "137112412989", Name: "al2023-ami-*"}},
		},
		{
			image:    "123456789012/my-custom-image-*",
			expected: []karpenterAMITerm{{Owner: "123456789012", Name: "my-custom-image-*"}},
		},
		{
			image: "ssm:",
			error: true,
		},
		{
			image: "https://example.com/image",
			error: true,
		},
		{
			image: "/missing-owner",
			error: true,
		},
		{
			image: "missing-name/",
			error: true,
		},
	}

	for _, g := range grid {
		t.Run(g.image, func(t *testing.T) {
			actual, err := buildKarpenterAMITerms(g.image)
			if g.error {
				if err == nil {
					t.Fatalf("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %#v, got %#v", g.expected, actual)
			}
		})
	}
}

func TestKarpenterInstanceTypes(t *testing.T) {
	ig := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			MachineType: "m6i.large, c6i.large, m6i.large",
			MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
				Instances: []string{"r6i.large", "c6i.large"},
			},
		},
	}
	expected := []string{"c6i.large", "m6i.large", "r6i.large"}

	actual := karpenterInstanceTypes(ig)
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("expected %#v, got %#v", expected, actual)
	}
}

func TestKarpenterCapacityTypes(t *testing.T) {
	grid := []struct {
		desc     string
		ig       *kops.InstanceGroup
		expected []string
	}{
		{
			desc:     "default",
			ig:       &kops.InstanceGroup{},
			expected: []string{"on-demand"},
		},
		{
			desc: "max price",
			ig: &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					MaxPrice: new("0.10"),
				},
			},
			expected: []string{"spot"},
		},
		{
			desc: "mixed",
			ig: &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
						OnDemandAboveBase: new(int64(50)),
					},
				},
			},
			expected: []string{"on-demand", "spot"},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			actual := karpenterCapacityTypes(g.ig)
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %#v, got %#v", g.expected, actual)
			}
		})
	}
}

func TestKarpenterRequirements(t *testing.T) {
	osRequirement := karpenterRequirement{Key: "kubernetes.io/os", Operator: "In", Values: []string{"linux"}}
	onDemand := karpenterRequirement{Key: "karpenter.sh/capacity-type", Operator: "In", Values: []string{"on-demand"}}
	quantity := func(s string) *resource.Quantity {
		q := resource.MustParse(s)
		return &q
	}

	grid := []struct {
		desc     string
		spec     kops.InstanceGroupSpec
		expected []karpenterRequirement
	}{
		{
			// Regression guard: without instanceRequirements the output must not move.
			desc: "no instanceRequirements keeps the instance type list",
			spec: kops.InstanceGroupSpec{MachineType: "t3.medium"},
			expected: []karpenterRequirement{
				osRequirement,
				{Key: "node.kubernetes.io/instance-type", Operator: "In", Values: []string{"t3.medium"}},
				onDemand,
			},
		},
		{
			desc: "cpu bounds",
			spec: kops.InstanceGroupSpec{
				MachineType: "t3.medium",
				MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
					InstanceRequirements: &kops.InstanceRequirementsSpec{
						CPU: &kops.MinMaxSpec{Min: quantity("2"), Max: quantity("16")},
					},
				},
			},
			expected: []karpenterRequirement{
				osRequirement,
				{Key: "node.kubernetes.io/instance-type", Operator: "In", Values: []string{"t3.medium"}},
				{Key: "karpenter.k8s.aws/instance-cpu", Operator: "Gte", Values: []string{"2"}},
				{Key: "karpenter.k8s.aws/instance-cpu", Operator: "Lte", Values: []string{"16"}},
				onDemand,
			},
		},
		{
			desc: "memory bounds",
			spec: kops.InstanceGroupSpec{
				MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
					InstanceRequirements: &kops.InstanceRequirementsSpec{
						Memory: &kops.MinMaxSpec{Min: quantity("2Gi"), Max: quantity("64Gi")},
					},
				},
			},
			expected: []karpenterRequirement{
				osRequirement,
				{Key: "karpenter.k8s.aws/instance-memory", Operator: "Gte", Values: []string{"2048"}},
				{Key: "karpenter.k8s.aws/instance-memory", Operator: "Lte", Values: []string{"65536"}},
				onDemand,
			},
		},
		{
			desc: "instanceRequirements combine with the instance type list",
			spec: kops.InstanceGroupSpec{
				MachineType: "t3.medium",
				MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
					Instances: []string{"m6i.large"},
					InstanceRequirements: &kops.InstanceRequirementsSpec{
						CPU: &kops.MinMaxSpec{Min: quantity("2")},
					},
				},
			},
			expected: []karpenterRequirement{
				osRequirement,
				{Key: "node.kubernetes.io/instance-type", Operator: "In", Values: []string{"m6i.large", "t3.medium"}},
				{Key: "karpenter.k8s.aws/instance-cpu", Operator: "Gte", Values: []string{"2"}},
				onDemand,
			},
		},
		{
			desc: "excluded instance types and families",
			spec: kops.InstanceGroupSpec{
				MixedInstancesPolicy: &kops.MixedInstancesPolicySpec{
					InstanceRequirements: &kops.InstanceRequirementsSpec{
						ExcludedInstanceTypes: []string{"m3.*", "t2.nano", "c3.*", "t2.micro"},
					},
				},
			},
			expected: []karpenterRequirement{
				osRequirement,
				{Key: "karpenter.k8s.aws/instance-family", Operator: "NotIn", Values: []string{"c3", "m3"}},
				{Key: "node.kubernetes.io/instance-type", Operator: "NotIn", Values: []string{"t2.micro", "t2.nano"}},
				onDemand,
			},
		},
	}

	tf := &TemplateFunctions{}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			actual := tf.karpenterRequirements(&kops.InstanceGroup{Spec: g.spec})
			if diff := cmp.Diff(g.expected, actual); diff != "" {
				t.Errorf("unexpected requirements, diff=%v", diff)
			}
		})
	}
}

func TestKarpenterQuantityConversion(t *testing.T) {
	grid := []struct {
		desc     string
		quantity string
		convert  func(*resource.Quantity) int64
		expected int64
	}{
		{desc: "cpu whole number", quantity: "4", convert: quantityToCount, expected: 4},
		// Binary suffixes are exact; decimal ones are not, so the rounding direction matters.
		{desc: "2Gi rounds to 2048", quantity: "2Gi", convert: quantityToMiBRoundUp, expected: 2048},
		{desc: "2G rounds up to 1908", quantity: "2G", convert: quantityToMiBRoundUp, expected: 1908},
		{desc: "2G rounds down to 1907", quantity: "2G", convert: quantityToMiBRoundDown, expected: 1907},
		{desc: "64Gi rounds to 65536", quantity: "64Gi", convert: quantityToMiBRoundDown, expected: 65536},
		{desc: "1000Mi is exact", quantity: "1000Mi", convert: quantityToMiBRoundUp, expected: 1000},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			q := resource.MustParse(g.quantity)
			actual := g.convert(&q)
			if actual != g.expected {
				t.Errorf("expected %d, got %d", g.expected, actual)
			}
		})
	}
}

func TestBuildKarpenterKubeletConfiguration(t *testing.T) {
	grid := []struct {
		desc     string
		kubelet  *kops.KubeletConfigSpec
		expected *karpenterKubeletConfiguration
	}{
		{
			desc: "no kubelet config",
		},
		{
			desc:    "kubelet config without maxPods",
			kubelet: &kops.KubeletConfigSpec{},
		},
		{
			desc:     "maxPods set",
			kubelet:  &kops.KubeletConfigSpec{MaxPods: new(int32(50))},
			expected: &karpenterKubeletConfiguration{MaxPods: new(int32(50))},
		},
		{
			desc: "systemReserved and kubeReserved set",
			kubelet: &kops.KubeletConfigSpec{
				SystemReserved: map[string]string{"cpu": "500m", "memory": "1G"},
				KubeReserved:   map[string]string{"cpu": "500m", "memory": "1G"},
			},
			expected: &karpenterKubeletConfiguration{
				SystemReserved: map[string]string{"cpu": "500m", "memory": "1G"},
				KubeReserved:   map[string]string{"cpu": "500m", "memory": "1G"},
			},
		},
		{
			desc: "all supported fields set",
			kubelet: &kops.KubeletConfigSpec{
				MaxPods:        new(int32(50)),
				SystemReserved: map[string]string{"cpu": "500m"},
				KubeReserved:   map[string]string{"memory": "1G"},
				EvictionHard:   new("memory.available<250Mi"),
			},
			expected: &karpenterKubeletConfiguration{
				MaxPods:        new(int32(50)),
				SystemReserved: map[string]string{"cpu": "500m"},
				KubeReserved:   map[string]string{"memory": "1G"},
				EvictionHard:   map[string]string{"memory.available": "250Mi", "nodefs.available": "0%"},
			},
		},
		{
			desc:    "unsupported field only is ignored",
			kubelet: &kops.KubeletConfigSpec{KubeReservedCgroup: "/kube"},
		},
		{
			desc: "evictionHard kOps default",
			kubelet: &kops.KubeletConfigSpec{
				EvictionHard: new("memory.available<100Mi,nodefs.available<10%,nodefs.inodesFree<5%,imagefs.available<10%,imagefs.inodesFree<5%"),
			},
			expected: &karpenterKubeletConfiguration{
				EvictionHard: map[string]string{
					"memory.available": "100Mi",
					"nodefs.available": "10%",
				},
			},
		},
		{
			desc: "evictionHard with only nodefs.available",
			kubelet: &kops.KubeletConfigSpec{
				EvictionHard: new("nodefs.available<15%,pid.available<5%"),
			},
			expected: &karpenterKubeletConfiguration{
				EvictionHard: map[string]string{"memory.available": "0%", "nodefs.available": "15%"},
			},
		},
		{
			desc: "evictionHard without the signals that reduce allocatable capacity",
			kubelet: &kops.KubeletConfigSpec{
				EvictionHard: new("imagefs.available<10%,pid.available<5%"),
			},
			expected: &karpenterKubeletConfiguration{
				EvictionHard: map[string]string{"memory.available": "0%", "nodefs.available": "0%"},
			},
		},
		{
			desc: "evictionHard repeated signal, last value wins",
			kubelet: &kops.KubeletConfigSpec{
				EvictionHard: new("memory.available<250Mi, memory.available<500Mi"),
			},
			expected: &karpenterKubeletConfiguration{
				EvictionHard: map[string]string{"memory.available": "500Mi", "nodefs.available": "0%"},
			},
		},
		{
			desc:    "empty evictionHard",
			kubelet: &kops.KubeletConfigSpec{EvictionHard: new("")},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleNode,
					Kubelet: g.kubelet,
				},
			}
			actual, err := buildKarpenterKubeletConfiguration(ig)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %#v, got %#v", g.expected, actual)
			}
		})
	}
}

func TestBuildKarpenterKubeletConfigurationInvalidEvictionHard(t *testing.T) {
	ig := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			Role:    kops.InstanceGroupRoleNode,
			Kubelet: &kops.KubeletConfigSpec{EvictionHard: new("memory.available")},
		},
	}
	if _, err := buildKarpenterKubeletConfiguration(ig); err == nil {
		t.Errorf("expected an error for an eviction threshold without a value")
	}
}

func TestBuildKarpenterMetadataOptions(t *testing.T) {
	grid := []struct {
		desc             string
		instanceMetadata *kops.InstanceMetadataOptions
		ipv6Only         bool
		expected         *karpenterMetadataOptions
	}{
		{
			desc: "no instanceMetadata",
		},
		{
			desc:             "empty instanceMetadata",
			instanceMetadata: &kops.InstanceMetadataOptions{},
		},
		{
			desc:             "hop limit set",
			instanceMetadata: &kops.InstanceMetadataOptions{HTTPPutResponseHopLimit: new(int64(3))},
			expected:         &karpenterMetadataOptions{HTTPPutResponseHopLimit: new(int64(3))},
		},
		{
			desc:             "httpTokens set",
			instanceMetadata: &kops.InstanceMetadataOptions{HTTPTokens: new("optional")},
			expected:         &karpenterMetadataOptions{HTTPTokens: new("optional")},
		},
		{
			desc: "both set",
			instanceMetadata: &kops.InstanceMetadataOptions{
				HTTPPutResponseHopLimit: new(int64(2)),
				HTTPTokens:              new("required"),
			},
			expected: &karpenterMetadataOptions{
				HTTPPutResponseHopLimit: new(int64(2)),
				HTTPTokens:              new("required"),
			},
		},
		{
			desc:     "IPv6-only cluster enables the IPv6 endpoint",
			ipv6Only: true,
			expected: &karpenterMetadataOptions{HTTPProtocolIPv6: new("enabled")},
		},
		{
			desc:             "IPv6-only cluster with hop limit set",
			instanceMetadata: &kops.InstanceMetadataOptions{HTTPPutResponseHopLimit: new(int64(2))},
			ipv6Only:         true,
			expected: &karpenterMetadataOptions{
				HTTPProtocolIPv6:        new("enabled"),
				HTTPPutResponseHopLimit: new(int64(2)),
			},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:             kops.InstanceGroupRoleNode,
					InstanceMetadata: g.instanceMetadata,
				},
			}
			actual := buildKarpenterMetadataOptions(ig, g.ipv6Only)
			if diff := cmp.Diff(g.expected, actual); diff != "" {
				t.Errorf("unexpected metadataOptions (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildKarpenterBlockDeviceMappings(t *testing.T) {
	// rootEBS returns the defaults every case starts from, so that each case below
	// only has to state what it changes.
	rootEBS := func(mutators ...func(*karpenterBlockDeviceEBS)) *karpenterBlockDeviceEBS {
		ebs := &karpenterBlockDeviceEBS{
			DeleteOnTermination: new(true),
			Encrypted:           new(true),
			IOPS:                new(int64(3000)),
			Throughput:          new(int64(125)),
			VolumeSize:          "128Gi",
			VolumeType:          "gp3",
		}
		for _, mutate := range mutators {
			mutate(ebs)
		}
		return ebs
	}

	grid := []struct {
		desc            string
		role            kops.InstanceGroupRole
		rootVolume      *kops.InstanceRootVolumeSpec
		volumes         []kops.VolumeSpec
		expected        *karpenterBlockDeviceEBS
		expectedVolumes []karpenterBlockDeviceMapping
		expectError     bool
	}{
		{
			desc:     "no rootVolume uses the kOps defaults",
			expected: rootEBS(),
		},
		{
			desc:       "empty rootVolume uses the kOps defaults",
			rootVolume: &kops.InstanceRootVolumeSpec{},
			expected:   rootEBS(),
		},
		{
			desc:       "explicit size",
			rootVolume: &kops.InstanceRootVolumeSpec{Size: new(int32(200))},
			expected:   rootEBS(func(e *karpenterBlockDeviceEBS) { e.VolumeSize = "200Gi" }),
		},
		{
			desc:       "zero size falls back to the role default",
			rootVolume: &kops.InstanceRootVolumeSpec{Size: new(int32(0))},
			expected:   rootEBS(),
		},
		{
			desc:     "control plane role default size",
			role:     kops.InstanceGroupRoleControlPlane,
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) { e.VolumeSize = "64Gi" }),
		},
		{
			desc:       "gp2 drops iops and throughput",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("gp2"), IOPS: new(int32(4000)), Throughput: new(int32(200))},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "gp2"
				e.IOPS = nil
				e.Throughput = nil
			}),
		},
		{
			desc:       "standard drops iops and throughput",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("standard")},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "standard"
				e.IOPS = nil
				e.Throughput = nil
			}),
		},
		{
			desc:       "io2 below the iops floor is raised",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("io2"), IOPS: new(int32(50))},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "io2"
				e.IOPS = new(int64(100))
				e.Throughput = nil
			}),
		},
		{
			desc:       "io1 above the iops floor is kept",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("io1"), IOPS: new(int32(5000)), Throughput: new(int32(200))},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "io1"
				e.IOPS = new(int64(5000))
				e.Throughput = nil
			}),
		},
		{
			desc:       "gp3 below the floors is raised",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("gp3"), IOPS: new(int32(100)), Throughput: new(int32(50))},
			expected:   rootEBS(),
		},
		{
			desc:       "gp3 above the floors is kept",
			rootVolume: &kops.InstanceRootVolumeSpec{Type: new("gp3"), IOPS: new(int32(6000)), Throughput: new(int32(250))},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.IOPS = new(int64(6000))
				e.Throughput = new(int64(250))
			}),
		},
		{
			desc: "encryption disabled drops the key",
			rootVolume: &kops.InstanceRootVolumeSpec{
				Encryption:    new(false),
				EncryptionKey: new("arn:aws:kms:us-test-1:123456789012:key/test"),
			},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) { e.Encrypted = new(false) }),
		},
		{
			desc: "encryption enabled keeps the key",
			rootVolume: &kops.InstanceRootVolumeSpec{
				Encryption:    new(true),
				EncryptionKey: new("arn:aws:kms:us-test-1:123456789012:key/test"),
			},
			expected: rootEBS(func(e *karpenterBlockDeviceEBS) {
				e.KMSKeyID = new("arn:aws:kms:us-test-1:123456789012:key/test")
			}),
		},
		{
			// Matches the ASG launch template path, which only honours the key when
			// encryption is set explicitly rather than defaulted.
			desc:       "encryption key without explicit encryption is ignored",
			rootVolume: &kops.InstanceRootVolumeSpec{EncryptionKey: new("arn:aws:kms:us-test-1:123456789012:key/test")},
			expected:   rootEBS(),
		},
		{
			// The Karpenter IAM policy grants KMS access on the same condition, so an
			// empty key must be dropped here rather than emitted as kmsKeyID: "".
			desc: "empty encryption key is dropped",
			rootVolume: &kops.InstanceRootVolumeSpec{
				Encryption:    new(true),
				EncryptionKey: new(""),
			},
			expected: rootEBS(),
		},
		{
			desc:        "unknown role",
			role:        kops.InstanceGroupRole("Bogus"),
			expectError: true,
		},
		{
			desc:     "volumes follow the root volume",
			volumes:  []kops.VolumeSpec{{Device: "/dev/sdf", Size: 50}},
			expected: rootEBS(),
			expectedVolumes: []karpenterBlockDeviceMapping{
				buildKarpenterVolumeBlockDeviceMapping(kops.VolumeSpec{Device: "/dev/sdf", Size: 50}),
			},
		},
		{
			desc:        "volume on the root device",
			volumes:     []kops.VolumeSpec{{Device: "/dev/xvda", Size: 10}},
			expectError: true,
		},
		{
			desc:        "volume on the root device without the /dev/ prefix",
			volumes:     []kops.VolumeSpec{{Device: "xvda", Size: 10}},
			expectError: true,
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			role := g.role
			if role == "" {
				role = kops.InstanceGroupRoleNode
			}
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:       role,
					RootVolume: g.rootVolume,
					Volumes:    g.volumes,
				},
			}
			actual, err := buildKarpenterBlockDeviceMappings(ig, "/dev/xvda")
			if g.expectError {
				if err == nil {
					t.Fatalf("expected an error, got %#v", actual)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			expected := []karpenterBlockDeviceMapping{
				{
					DeviceName: "/dev/xvda",
					EBS:        g.expected,
					RootVolume: new(true),
				},
			}
			expected = append(expected, g.expectedVolumes...)
			if diff := cmp.Diff(expected, actual); diff != "" {
				t.Errorf("unexpected blockDeviceMappings, diff=%v", diff)
			}
		})
	}
}

func TestBuildKarpenterVolumeBlockDeviceMapping(t *testing.T) {
	volumeEBS := func(mutators ...func(*karpenterBlockDeviceEBS)) *karpenterBlockDeviceEBS {
		ebs := &karpenterBlockDeviceEBS{
			DeleteOnTermination: new(true),
			Encrypted:           new(true),
			IOPS:                new(int64(3000)),
			Throughput:          new(int64(125)),
			VolumeSize:          "100Gi",
			VolumeType:          "gp3",
		}
		for _, mutate := range mutators {
			mutate(ebs)
		}
		return ebs
	}

	grid := []struct {
		desc     string
		volume   kops.VolumeSpec
		expected *karpenterBlockDeviceEBS
	}{
		{
			desc:     "defaults",
			volume:   kops.VolumeSpec{},
			expected: volumeEBS(),
		},
		{
			desc:   "gp3 with iops and throughput",
			volume: kops.VolumeSpec{Type: "gp3", IOPS: new(int64(6000)), Throughput: new(int64(500))},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.IOPS = new(int64(6000))
				e.Throughput = new(int64(500))
			}),
		},
		{
			desc:   "io2 defaults iops and drops throughput",
			volume: kops.VolumeSpec{Type: "io2", Throughput: new(int64(500))},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "io2"
				e.IOPS = new(int64(100))
				e.Throughput = nil
			}),
		},
		{
			desc:   "io1 keeps iops",
			volume: kops.VolumeSpec{Type: "io1", IOPS: new(int64(4000))},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "io1"
				e.IOPS = new(int64(4000))
				e.Throughput = nil
			}),
		},
		{
			desc:   "st1 drops iops and throughput",
			volume: kops.VolumeSpec{Type: "st1", IOPS: new(int64(4000)), Throughput: new(int64(500))},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.VolumeType = "st1"
				e.IOPS = nil
				e.Throughput = nil
			}),
		},
		{
			desc: "retained, unencrypted volume",
			volume: kops.VolumeSpec{
				DeleteOnTermination: new(false),
				Encrypted:           new(false),
			},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.DeleteOnTermination = new(false)
				e.Encrypted = new(false)
			}),
		},
		{
			desc:   "encryption key",
			volume: kops.VolumeSpec{Key: new("arn:aws:kms:us-test-1:123456789012:key/test")},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) {
				e.KMSKeyID = new("arn:aws:kms:us-test-1:123456789012:key/test")
			}),
		},
		{
			desc: "encryption key of an unencrypted volume is dropped",
			volume: kops.VolumeSpec{
				Encrypted: new(false),
				Key:       new("arn:aws:kms:us-test-1:123456789012:key/test"),
			},
			expected: volumeEBS(func(e *karpenterBlockDeviceEBS) { e.Encrypted = new(false) }),
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			volume := g.volume
			volume.Device = "/dev/sdf"
			volume.Size = 100
			expected := karpenterBlockDeviceMapping{
				DeviceName: "/dev/sdf",
				EBS:        g.expected,
			}
			actual := buildKarpenterVolumeBlockDeviceMapping(volume)
			if diff := cmp.Diff(expected, actual); diff != "" {
				t.Errorf("unexpected blockDeviceMapping, diff=%v", diff)
			}
		})
	}
}

func TestKarpenterRootDeviceNameWithoutAWSCloud(t *testing.T) {
	tf := &TemplateFunctions{}
	if _, err := tf.karpenterRootDeviceName("ami-12345678"); err == nil {
		t.Errorf("expected an error when the cloud is not an AWS cloud")
	}
}

func TestKarpenterAssociatePublicIP(t *testing.T) {
	tf := &TemplateFunctions{}
	tf.Cluster = &kops.Cluster{
		Spec: kops.ClusterSpec{
			Networking: kops.NetworkingSpec{
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "public", Type: kops.SubnetTypePublic},
					{Name: "utility", Type: kops.SubnetTypeUtility},
					{Name: "private", Type: kops.SubnetTypePrivate},
					{Name: "dualstack", Type: kops.SubnetTypeDualStack},
					{Name: "bogus", Type: kops.SubnetType("Bogus")},
				},
			},
		},
	}

	grid := []struct {
		desc              string
		subnets           []string
		associatePublicIP *bool
		expected          *bool
		expectError       bool
	}{
		{
			desc:     "public subnet defaults to true",
			subnets:  []string{"public"},
			expected: new(true),
		},
		{
			desc:     "utility subnet defaults to true",
			subnets:  []string{"utility"},
			expected: new(true),
		},
		{
			desc:              "public subnet honors explicit false",
			subnets:           []string{"public"},
			associatePublicIP: new(false),
			expected:          new(false),
		},
		{
			desc:              "public subnet honors explicit true",
			subnets:           []string{"public"},
			associatePublicIP: new(true),
			expected:          new(true),
		},
		{
			desc:     "private subnet is false",
			subnets:  []string{"private"},
			expected: new(false),
		},
		{
			desc:     "dualstack subnet is false",
			subnets:  []string{"dualstack"},
			expected: new(false),
		},
		{
			desc:              "private subnet ignores explicit true",
			subnets:           []string{"private"},
			associatePublicIP: new(true),
			expected:          new(false),
		},
		{
			desc:        "no subnets is an error",
			subnets:     nil,
			expectError: true,
		},
		{
			desc:        "unknown subnet name is an error",
			subnets:     []string{"missing"},
			expectError: true,
		},
		{
			desc:        "unknown subnet type is an error",
			subnets:     []string{"bogus"},
			expectError: true,
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := &kops.InstanceGroup{
				Spec: kops.InstanceGroupSpec{
					Role:              kops.InstanceGroupRoleNode,
					Subnets:           g.subnets,
					AssociatePublicIP: g.associatePublicIP,
				},
			}
			ig.Name = "nodes"

			actual, err := tf.karpenterAssociatePublicIP(ig)
			if g.expectError {
				if err == nil {
					t.Fatalf("expected error, got %v", fi.ValueOf(actual))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %v, got %v", fi.ValueOf(g.expected), fi.ValueOf(actual))
			}
		})
	}
}

func TestKarpenterEC2NodeClassTags(t *testing.T) {
	tags := map[string]string{
		"":                                                 "empty",
		"KubernetesCluster":                                "example.com",
		"k8s.io/role/node":                                 "1",
		"kops.k8s.io/instancegroup":                        "nodes",
		"kubernetes.io/cluster/example.com":                "owned",
		"eks:eks-cluster-name":                             "example",
		"karpenter.sh/nodepool":                            "nodes",
		"karpenter.sh/nodeclaim":                           "claim",
		"karpenter.k8s.aws/ec2nodeclass":                   "nodes",
		"node-template/label/karpenter.sh/nodepool":        "nodes",
		"node-template/label/node-role.kubernetes.io/node": "",
	}
	expected := map[string]string{
		"KubernetesCluster":                                "example.com",
		"k8s.io/role/node":                                 "1",
		"kops.k8s.io/instancegroup":                        "nodes",
		"node-template/label/karpenter.sh/nodepool":        "nodes",
		"node-template/label/node-role.kubernetes.io/node": "",
	}

	actual := karpenterEC2NodeClassTags(tags)
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("expected %#v, got %#v", expected, actual)
	}
}

func TestKarpenterNodePoolTemplateLabels(t *testing.T) {
	labels := map[string]string{
		"kops.k8s.io/instancegroup":             "nodes",
		"karpenter.sh/nodepool":                 "nodes",
		"karpenter.k8s.aws/ec2nodeclass":        "nodes",
		"kubernetes.io/hostname":                "ip-10-0-0-1",
		"node-role.kubernetes.io/node":          "",
		"node-restriction.kubernetes.io/worker": "true",
		"example.com/team":                      "platform",
		"team.kubernetes.io/owner":              "platform",
	}
	expected := map[string]string{
		"kops.k8s.io/instancegroup":             "nodes",
		"node-role.kubernetes.io/node":          "",
		"node-restriction.kubernetes.io/worker": "true",
		"example.com/team":                      "platform",
		"team.kubernetes.io/owner":              "platform",
	}

	actual := karpenterNodePoolTemplateLabels(labels)
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("expected %#v, got %#v", expected, actual)
	}
}

func TestKarpenterInstanceGroupsManaged(t *testing.T) {
	karpenterIG := &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "karpenter"},
		Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode, Manager: kops.InstanceManagerKarpenter},
	}
	asgIG := &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "asg"},
		Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode, Manager: kops.InstanceManagerCloudGroup},
	}

	grid := []struct {
		desc      string
		karpenter *kops.KarpenterConfig
		expected  []string
	}{
		{
			desc: "disabled",
		},
		{
			desc:      "managed by kOps",
			karpenter: &kops.KarpenterConfig{Enabled: true},
			expected:  []string{"karpenter"},
		},
		{
			desc:      "explicitly managed by kOps",
			karpenter: &kops.KarpenterConfig{Enabled: true, Managed: new(true)},
			expected:  []string{"karpenter"},
		},
		{
			desc:      "not managed by kOps",
			karpenter: &kops.KarpenterConfig{Enabled: true, Managed: new(false)},
		},
	}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			tf := &TemplateFunctions{tasks: map[string]fi.CloudupTask{}}
			tf.Cluster = &kops.Cluster{}
			tf.Cluster.Spec.CloudProvider.AWS = &kops.AWSSpec{}
			tf.Cluster.Spec.Karpenter = g.karpenter
			tf.InstanceGroups = []*kops.InstanceGroup{karpenterIG, asgIG}

			var names []string
			for _, ig := range tf.KarpenterInstanceGroups() {
				names = append(names, ig.Name)
			}
			if !reflect.DeepEqual(names, g.expected) {
				t.Errorf("expected %v, got %v", g.expected, names)
			}
		})
	}
}
