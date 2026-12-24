/*
Copyright 2017 The Kubernetes Authors.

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

package validation

import (
	"strings"
	"testing"

	"k8s.io/kops/pkg/nodeidentity/aws"

	"k8s.io/apimachinery/pkg/api/resource"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/featureflag"
)

func s(v string) *string {
	return new(v)
}

func TestValidateInstanceProfile(t *testing.T) {
	grid := []struct {
		Input          *kops.IAMProfileSpec
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("arn:aws:iam::123456789012:instance-profile/S3Access"),
			},
		},
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("arn:aws:iam::123456789012:instance-profile/has/path/S3Access"),
			},
		},
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("arn:aws-cn:iam::123456789012:instance-profile/has/path/S3Access"),
			},
		},
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("arn:aws-us-gov:iam::123456789012:instance-profile/has/path/S3Access"),
			},
		},
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("42"),
			},
			ExpectedErrors: []string{"Invalid value::iam.profile"},
			ExpectedDetail: "Instance Group IAM Instance Profile must be a valid aws arn such as arn:aws:iam::123456789012:instance-profile/KopsExampleRole",
		},
		{
			Input: &kops.IAMProfileSpec{
				Profile: s("arn:aws:iam::123456789012:group/division_abc/subdivision_xyz/product_A/Developers"),
			},
			ExpectedErrors: []string{"Invalid value::iam.profile"},
			ExpectedDetail: "Instance Group IAM Instance Profile must be a valid aws arn such as arn:aws:iam::123456789012:instance-profile/KopsExampleRole",
		},
	}

	for _, g := range grid {
		allErrs := validateInstanceProfile(g.Input, field.NewPath("iam"))
		testErrors(t, g.Input, allErrs, g.ExpectedErrors)

		if g.ExpectedDetail != "" {
			found := false
			for _, err := range allErrs {
				if err.Detail == g.ExpectedDetail {
					found = true
				}
			}
			if !found {
				for _, err := range allErrs {
					t.Logf("found detail: %q", err.Detail)
				}

				t.Errorf("did not find expected error %q", g.ExpectedDetail)
			}
		}
	}
}

func TestValidMasterInstanceGroup(t *testing.T) {
	grid := []struct {
		Cluster        *kops.Cluster
		IG             *kops.InstanceGroup
		ExpectedErrors int
		Description    string
	}{
		{
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					EtcdClusters: []kops.EtcdClusterSpec{
						{
							Name: "main",
							Members: []kops.EtcdMemberSpec{
								{
									Name:          "a",
									InstanceGroup: new("eu-central-1a"),
								},
								{
									Name:          "b",
									InstanceGroup: new("eu-central-1b"),
								},
								{
									Name:          "c",
									InstanceGroup: new("eu-central-1c"),
								},
							},
						},
					},
				},
			},
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role: kops.InstanceGroupRoleControlPlane,
				},
			},
			ExpectedErrors: 0,
			Description:    "Valid instance group failed to validate",
		},
		{
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					EtcdClusters: []kops.EtcdClusterSpec{
						{
							Name: "main",
							Members: []kops.EtcdMemberSpec{
								{
									Name:          "a",
									InstanceGroup: new("eu-central-1a"),
								},
								{
									Name:          "b",
									InstanceGroup: new("eu-central-1b"),
								},
								{
									Name:          "c",
									InstanceGroup: new("eu-central-1c"),
								},
							},
						},
					},
				},
			},
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1d",
				},
				Spec: kops.InstanceGroupSpec{
					Role: kops.InstanceGroupRoleControlPlane,
				},
			},
			ExpectedErrors: 1,
			Description:    "Master IG without etcd member validated",
		},
	}

	for _, g := range grid {
		errList := ValidateControlPlaneInstanceGroup(g.IG, g.Cluster)
		if len(errList) != g.ExpectedErrors {
			t.Error(g.Description)
		}
	}
}

func TestValidBootDevice(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
		},
	}
	grid := []struct {
		volumeType string
		expected   []string
	}{
		{
			volumeType: "standard",
		},
		{
			volumeType: "gp3",
		},
		{
			volumeType: "gp2",
		},
		{
			volumeType: "io1",
		},
		{
			volumeType: "io2",
		},
		{
			volumeType: "st1",
			expected:   []string{"Unsupported value::spec.rootVolume.type"},
		},
		{
			volumeType: "sc1",
			expected:   []string{"Unsupported value::spec.rootVolume.type"},
		},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()
		ig.Spec.RootVolume = &kops.InstanceRootVolumeSpec{
			Type: new(g.volumeType),
		}
		errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
		testErrors(t, g.volumeType, errs, g.expected)
	}
}

func TestValidAzureRootVolumeType(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				Azure: &kops.AzureSpec{},
			},
		},
	}
	grid := []struct {
		volumeType string
		expected   []string
	}{
		{volumeType: "StandardSSD_LRS"},
		{volumeType: "Premium_ZRS"},
		{volumeType: "ResourceDisk"},
		{volumeType: "NvmeDisk"},
		// Ultra disks cannot be OS disks.
		{volumeType: "UltraSSD_LRS", expected: []string{"Unsupported value::spec.rootVolume.type"}},
		{volumeType: "gp3", expected: []string{"Unsupported value::spec.rootVolume.type"}},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()
		ig.Spec.RootVolume = &kops.InstanceRootVolumeSpec{Type: new(g.volumeType)}
		errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
		testErrors(t, g.volumeType, errs, g.expected)
	}
}

func TestCrossValidateInstanceGroupContainerdRegistryMirrors(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
		},
	}
	ig := createMinimalInstanceGroup()
	ig.Spec.Containerd = &kops.ContainerdConfig{
		RegistryMirrors: map[string][]string{
			"*":         {"https://mirror.example.com", "HTTPS://mirror.example.com"},
			"docker.io": {"localhost:5000", "http://localhost:5000"},
		},
	}
	expected := []string{
		"Invalid value::spec.containerd.registryMirrors[*][1]",
		"Invalid value::spec.containerd.registryMirrors[docker.io][0]",
	}
	errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
	testErrors(t, ig.Spec.Containerd.RegistryMirrors, errs, expected)
	if len(errs) != len(expected) {
		t.Errorf("expected %d errors, got %v", len(expected), errs)
	}
}

func TestValidNodeLabels(t *testing.T) {
	grid := []struct {
		label    string
		expected []string
	}{
		{
			label: "foo",
		},
		{
			label: "subdomain.domain.tld",
		},
		{
			label: "subdomain.domain.tld/foo",
		},
		{
			label:    "subdomain.domain.tld/foo/bar",
			expected: []string{"Invalid value::spec.nodeLabels"},
		},
	}

	for _, g := range grid {

		ig := createMinimalInstanceGroup()
		ig.Spec.NodeLabels = make(map[string]string)
		ig.Spec.NodeLabels[g.label] = "placeholder"
		errs := ValidateInstanceGroup(ig, nil, true)
		testErrors(t, g.label, errs, g.expected)
	}
}

func TestValidateNodeLabelsKeyAndValue(t *testing.T) {
	tooLongValue := "a123456789012345678901234567890123456789012345678901234567890123" // 64 chars
	grid := []struct {
		desc          string
		nodeLabels    map[string]string
		kubeletLabels map[string]string
		expected      []string
	}{
		{
			desc:       "valid key and empty value",
			nodeLabels: map[string]string{"example.com/role": ""},
		},
		{
			desc:          "valid kubelet nodeLabels",
			kubeletLabels: map[string]string{"topology.kubernetes.io/zone": "us-east-1a"},
		},
		{
			desc:       "invalid key with space",
			nodeLabels: map[string]string{"bad key": "val"},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:       "invalid key starting with hyphen",
			nodeLabels: map[string]string{"-bad": "val"},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:       "empty key",
			nodeLabels: map[string]string{"": "val"},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:       "invalid key with multiple slashes",
			nodeLabels: map[string]string{"subdomain.domain.tld/foo/bar": "val"},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:       "invalid value with space",
			nodeLabels: map[string]string{"example.com/team": "platform team"},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:       "invalid value exceeding 63 characters",
			nodeLabels: map[string]string{"example.com/long": tooLongValue},
			expected:   []string{"Invalid value::spec.nodeLabels"},
		},
		{
			desc:          "invalid kubelet nodeLabel value on InstanceGroup",
			kubeletLabels: map[string]string{"example.com/team": "platform team"},
			expected:      []string{"Invalid value::spec.kubelet.nodeLabels"},
		},
		{
			desc:          "invalid kubelet nodeLabel key on InstanceGroup",
			kubeletLabels: map[string]string{"bad key": "ok"},
			expected:      []string{"Invalid value::spec.kubelet.nodeLabels"},
		},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()
		ig.Spec.NodeLabels = g.nodeLabels
		if g.kubeletLabels != nil {
			ig.Spec.Kubelet = &kops.KubeletConfigSpec{
				NodeLabels: g.kubeletLabels,
			}
		}
		errs := ValidateInstanceGroup(ig, nil, true)
		testErrors(t, g.desc, errs, g.expected)
	}
}

func TestValidateInstanceGroupUpdate(t *testing.T) {
	grid := []struct {
		desc     string
		old, new kops.InstanceManager
		expected []string
	}{
		{desc: "same manager", old: kops.InstanceManagerKarpenter, new: kops.InstanceManagerKarpenter},
		{desc: "manager set to its default", old: "", new: kops.InstanceManagerCloudGroup},
		{desc: "cloud group to Karpenter", old: kops.InstanceManagerCloudGroup, new: kops.InstanceManagerKarpenter, expected: []string{"Forbidden::spec.manager"}},
		{desc: "Karpenter to cloud group", old: kops.InstanceManagerKarpenter, new: kops.InstanceManagerCloudGroup, expected: []string{"Forbidden::spec.manager"}},
		{desc: "Karpenter manager unset", old: kops.InstanceManagerKarpenter, new: "", expected: []string{"Forbidden::spec.manager"}},
	}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			old := &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{Manager: g.old}}
			ig := &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{Manager: g.new}}
			testErrors(t, g.desc, ValidateInstanceGroupUpdate(ig, old), g.expected)
		})
	}
}

func TestCrossValidateKarpenterInstanceGroup(t *testing.T) {
	awsCluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Karpenter: &kops.KarpenterConfig{Enabled: true},
		},
	}
	gceCluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				GCE: &kops.GCESpec{},
			},
			Karpenter: &kops.KarpenterConfig{Enabled: true},
		},
	}

	grid := []struct {
		desc     string
		cluster  *kops.Cluster
		role     kops.InstanceGroupRole
		image    string
		expected []string
	}{
		{
			desc:    "ami id",
			cluster: awsCluster,
			role:    kops.InstanceGroupRoleNode,
			image:   "ami-0123456789abcdef0",
		},
		{
			desc:    "ssm parameter",
			cluster: awsCluster,
			role:    kops.InstanceGroupRoleNode,
			image:   "ssm:/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id",
		},
		{
			desc:    "name",
			cluster: awsCluster,
			role:    kops.InstanceGroupRoleNode,
			image:   "kops-node-image",
		},
		{
			desc:    "owner and name",
			cluster: awsCluster,
			role:    kops.InstanceGroupRoleNode,
			image:   "ubuntu/images/hvm-ssd/ubuntu-noble-24.04-amd64-server-*",
		},
		{
			desc:     "not aws",
			cluster:  gceCluster,
			role:     kops.InstanceGroupRoleNode,
			image:    "ami-0123456789abcdef0",
			expected: []string{"Forbidden::spec.manager"},
		},
		{
			desc:     "not node",
			cluster:  awsCluster,
			role:     kops.InstanceGroupRoleAPIServer,
			image:    "ami-0123456789abcdef0",
			expected: []string{"Forbidden::spec.role"},
		},
		{
			desc: "addon disabled",
			cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
				},
			},
			role:     kops.InstanceGroupRoleNode,
			image:    "ami-0123456789abcdef0",
			expected: []string{"Forbidden::spec.manager"},
		},
		{
			desc:     "url image",
			cluster:  awsCluster,
			role:     kops.InstanceGroupRoleNode,
			image:    "https://example.com/image",
			expected: []string{"Invalid value::spec.image"},
		},
		{
			desc:     "empty ssm parameter",
			cluster:  awsCluster,
			role:     kops.InstanceGroupRoleNode,
			image:    "ssm:",
			expected: []string{"Invalid value::spec.image"},
		},
		{
			desc:     "missing owner",
			cluster:  awsCluster,
			role:     kops.InstanceGroupRoleNode,
			image:    "/missing-owner",
			expected: []string{"Invalid value::spec.image"},
		},
		{
			desc:     "missing name",
			cluster:  awsCluster,
			role:     kops.InstanceGroupRoleNode,
			image:    "missing-name/",
			expected: []string{"Invalid value::spec.image"},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Manager = kops.InstanceManagerKarpenter
			ig.Spec.Role = g.role
			ig.Spec.Image = g.image

			errs := CrossValidateInstanceGroup(ig, g.cluster, nil, true)
			testErrors(t, g.desc, errs, g.expected)
		})
	}
}

func TestValidateKarpenterEvictionHard(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Karpenter: &kops.KarpenterConfig{Enabled: true},
		},
	}
	invalid := []string{"Invalid value::spec.kubelet.evictionHard"}

	grid := []struct {
		desc         string
		manager      kops.InstanceManager
		evictionHard *string
		expected     []string
	}{
		{
			desc:    "not set",
			manager: kops.InstanceManagerKarpenter,
		},
		{
			desc:         "empty",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new(""),
		},
		{
			desc:         "kOps default",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<100Mi,nodefs.available<10%,nodefs.inodesFree<5%,imagefs.available<10%,imagefs.inodesFree<5%"),
		},
		{
			desc:         "percentage limits",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<0%,nodefs.available<100%"),
		},
		{
			desc:         "fractional percentage",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<2.5%"),
		},
		{
			desc:         "spaces around signals and values",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new(" memory.available < 100Mi , nodefs.available < 10% "),
		},
		{
			desc:         "other signals are not validated",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("imagefs.available<bogus,pid.available<"),
		},
		{
			desc:         "last value wins for a repeated signal",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<bogus,memory.available<100Mi"),
		},
		{
			desc:         "invalid value on an InstanceGroup that Karpenter does not manage",
			manager:      kops.InstanceManagerCloudGroup,
			evictionHard: new("memory.available<100MB"),
		},
		{
			desc:         "invalid quantity suffix",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<100MB"),
			expected:     invalid,
		},
		{
			desc:         "zero quantity",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<0"),
			expected:     invalid,
		},
		{
			desc:         "negative quantity",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<-100Mi"),
			expected:     invalid,
		},
		{
			desc:         "empty value",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("nodefs.available<"),
			expected:     invalid,
		},
		{
			desc:         "percentage above 100",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("nodefs.available<110%"),
			expected:     invalid,
		},
		{
			desc:         "negative percentage",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("nodefs.available<-1%"),
			expected:     invalid,
		},
		{
			desc:         "NaN percentage",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<NaN%"),
			expected:     invalid,
		},
		{
			desc:         "infinite percentage",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<Inf%"),
			expected:     invalid,
		},
		{
			desc:         "another form of 100%",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<100.0%"),
			expected:     invalid,
		},
		{
			desc:         "another form of 0%",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<0.0%"),
			expected:     invalid,
		},
		{
			desc:         "100% as an exponent",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("nodefs.available<1e2%"),
			expected:     invalid,
		},
		{
			desc:         "repeated percent sign",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<10%%"),
			expected:     invalid,
		},
		{
			desc:         "last value wins for a repeated signal, invalid",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<100Mi,memory.available<bogus"),
			expected:     invalid,
		},
		{
			desc:         "threshold without a value",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available"),
			expected:     invalid,
		},
		{
			desc:         "trailing comma",
			manager:      kops.InstanceManagerKarpenter,
			evictionHard: new("memory.available<100Mi,"),
			expected:     invalid,
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Manager = g.manager
			ig.Spec.Image = "ami-0123456789abcdef0"
			ig.Spec.Kubelet = &kops.KubeletConfigSpec{EvictionHard: g.evictionHard}

			errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
			testErrors(t, g.desc, errs, g.expected)
		})
	}
}

func TestValidateKarpenterEvictionHardReportsEachSignal(t *testing.T) {
	kubelet := &kops.KubeletConfigSpec{EvictionHard: new("nodefs.available<110%,memory.available<bogus")}
	errs := validateKarpenterEvictionHard(kubelet, field.NewPath("spec", "kubelet", "evictionHard"))
	if len(errs) != 2 {
		t.Fatalf("expected 2 errors, got %d: %v", len(errs), errs)
	}
	for i, signal := range []string{"memory.available", "nodefs.available"} {
		if !strings.Contains(errs[i].Detail, signal) {
			t.Errorf("expected error %d to be about %s, got %q", i, signal, errs[i].Detail)
		}
	}
}

func TestValidateKarpenterStaticCapacity(t *testing.T) {
	grid := []struct {
		desc         string
		minSize      *int32
		maxSize      *int32
		featureGates string
		expected     []string
	}{
		{
			desc:         "dynamic",
			featureGates: "StaticCapacity=false",
		},
		{
			desc:    "static with default feature gates",
			minSize: new(int32(4)),
		},
		{
			desc:         "static with custom feature gates",
			minSize:      new(int32(4)),
			featureGates: "NodeRepair=false,StaticCapacity=true",
		},
		{
			desc:         "static with final feature gate enabled",
			minSize:      new(int32(4)),
			featureGates: "StaticCapacity=false,StaticCapacity=true",
		},
		{
			desc:     "zero minSize",
			minSize:  new(int32(0)),
			expected: []string{"Invalid value::spec.minSize"},
		},
		{
			desc:     "negative minSize",
			minSize:  new(int32(-1)),
			expected: []string{"Invalid value::spec.minSize"},
		},
		{
			desc:         "custom feature gates omit static capacity",
			minSize:      new(int32(4)),
			featureGates: "NodeRepair=true",
			expected:     []string{"Forbidden::spec.minSize"},
		},
		{
			desc:         "whitespace feature gates",
			minSize:      new(int32(4)),
			featureGates: " ",
			expected:     []string{"Forbidden::spec.minSize"},
		},
		{
			desc:         "static capacity disabled",
			minSize:      new(int32(4)),
			featureGates: "StaticCapacity=false",
			expected:     []string{"Forbidden::spec.minSize"},
		},
		{
			desc:         "final feature gate disabled",
			minSize:      new(int32(4)),
			featureGates: "StaticCapacity=true,StaticCapacity=false",
			expected:     []string{"Forbidden::spec.minSize"},
		},
		{
			desc:    "maxSize for dynamic",
			maxSize: new(int32(4)),
		},
		{
			desc:    "maxSize for static",
			minSize: new(int32(4)),
			maxSize: new(int32(4)),
		},
		{
			desc:     "zero maxSize",
			maxSize:  new(int32(0)),
			expected: []string{"Invalid value::spec.maxSize"},
		},
		{
			desc:     "negative maxSize",
			maxSize:  new(int32(-1)),
			expected: []string{"Invalid value::spec.maxSize"},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
					Karpenter: &kops.KarpenterConfig{
						Enabled:      true,
						FeatureGates: g.featureGates,
					},
				},
			}
			ig := &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "some-ig",
				},
				Spec: kops.InstanceGroupSpec{
					Manager: kops.InstanceManagerKarpenter,
					Role:    kops.InstanceGroupRoleNode,
					Image:   "my-image",
					MinSize: g.minSize,
					MaxSize: g.maxSize,
				},
			}

			errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
			testErrors(t, g.desc, errs, g.expected)
		})
	}
}

func TestValidateKarpenterInstanceRequirements(t *testing.T) {
	quantity := func(s string) *resource.Quantity {
		q := resource.MustParse(s)
		return &q
	}

	grid := []struct {
		desc                  string
		cpu                   *kops.MinMaxSpec
		memory                *kops.MinMaxSpec
		excludedInstanceTypes []string
		expected              []string
	}{
		{
			desc:                  "valid requirements",
			cpu:                   &kops.MinMaxSpec{Min: quantity("2"), Max: quantity("16")},
			memory:                &kops.MinMaxSpec{Min: quantity("1"), Max: quantity("64Gi")},
			excludedInstanceTypes: []string{"m3.*", "t2.nano"},
		},
		{
			desc:     "fractional cpu",
			cpu:      &kops.MinMaxSpec{Min: quantity("500m")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.cpu.min"},
		},
		{
			desc:     "negative cpu",
			cpu:      &kops.MinMaxSpec{Max: quantity("-1")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.cpu.max"},
		},
		{
			desc:     "cpu exceeds Karpenter range",
			cpu:      &kops.MinMaxSpec{Max: quantity("5000000000")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.cpu.max"},
		},
		{
			desc:     "cpu maximum is zero",
			cpu:      &kops.MinMaxSpec{Max: quantity("0")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.cpu.max"},
		},
		{
			desc:     "cpu minimum exceeds maximum",
			cpu:      &kops.MinMaxSpec{Min: quantity("4"), Max: quantity("2")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.cpu.max"},
		},
		{
			desc:     "negative minimum",
			memory:   &kops.MinMaxSpec{Min: quantity("-1")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.min"},
		},
		{
			desc:     "negative maximum",
			memory:   &kops.MinMaxSpec{Max: quantity("-1")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.max"},
		},
		{
			desc:     "memory minimum exceeds Karpenter range",
			memory:   &kops.MinMaxSpec{Min: quantity("2147483648Mi")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.min"},
		},
		{
			desc:     "memory maximum exceeds Karpenter range",
			memory:   &kops.MinMaxSpec{Max: quantity("2147483648Mi")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.max"},
		},
		{
			desc:     "memory overflow",
			memory:   &kops.MinMaxSpec{Max: quantity("1e30")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.max"},
		},
		{
			desc:     "memory maximum rounds to zero",
			memory:   &kops.MinMaxSpec{Max: quantity("1")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.max"},
		},
		{
			desc:     "memory range inverted by rounding",
			memory:   &kops.MinMaxSpec{Min: quantity("2G"), Max: quantity("2G")},
			expected: []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.memory.max"},
		},
		{
			desc:                  "unsupported excluded instance wildcard",
			excludedInstanceTypes: []string{"m5.*large"},
			expected:              []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.excludedInstanceTypes[0]"},
		},
		{
			desc:                  "comma-separated excluded instance types",
			excludedInstanceTypes: []string{"m5.large,c5.large"},
			expected:              []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.excludedInstanceTypes[0]"},
		},
		{
			desc:                  "excluded instance type with slash",
			excludedInstanceTypes: []string{"not/an-instance-type"},
			expected:              []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.excludedInstanceTypes[0]"},
		},
		{
			desc:                  "overlong excluded instance family",
			excludedInstanceTypes: []string{strings.Repeat("a", 64) + ".*"},
			expected:              []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.excludedInstanceTypes[0]"},
		},
		{
			desc:                  "empty excluded instance type",
			excludedInstanceTypes: []string{" "},
			expected:              []string{"Invalid value::spec.mixedInstancesPolicy.instanceRequirements.excludedInstanceTypes[0]"},
		},
	}

	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Karpenter: &kops.KarpenterConfig{Enabled: true},
		},
	}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Manager = kops.InstanceManagerKarpenter
			ig.Spec.MixedInstancesPolicy = &kops.MixedInstancesPolicySpec{
				InstanceRequirements: &kops.InstanceRequirementsSpec{
					CPU:                   g.cpu,
					Memory:                g.memory,
					ExcludedInstanceTypes: g.excludedInstanceTypes,
				},
			}

			errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
			testErrors(t, g.desc, errs, g.expected)
		})
	}
}

func TestValidateKarpenterVolumes(t *testing.T) {
	const (
		invalidType       = "Unsupported value::spec.volumes[1].type"
		invalidIOPS       = "Invalid value::spec.volumes[1].iops"
		invalidThroughput = "Invalid value::spec.volumes[1].throughput"
	)

	grid := []struct {
		desc       string
		manager    *kops.InstanceManager
		volumeType string
		iops       *int64
		throughput *int64
		expected   []string
	}{
		{desc: "unknown type", volumeType: "gp4", expected: []string{invalidType}},
		{desc: "unknown type with low iops", volumeType: "gp4", iops: new(int64(1)), expected: []string{invalidType}},
		{desc: "type unset"},
		{desc: "standard", volumeType: "standard"},
		{desc: "io1", volumeType: "io1"},
		{desc: "io2", volumeType: "io2"},
		{desc: "gp2", volumeType: "gp2"},
		{desc: "sc1", volumeType: "sc1"},
		{desc: "st1", volumeType: "st1"},
		{desc: "gp3", volumeType: "gp3"},

		{desc: "io1 iops zero", volumeType: "io1", iops: new(int64(0)), expected: []string{invalidIOPS}},
		{desc: "io1 iops below minimum", volumeType: "io1", iops: new(int64(99)), expected: []string{invalidIOPS}},
		{desc: "io1 iops at minimum", volumeType: "io1", iops: new(int64(100))},
		{desc: "io1 low throughput", volumeType: "io1", throughput: new(int64(1))},
		{desc: "io2 iops zero", volumeType: "io2", iops: new(int64(0)), expected: []string{invalidIOPS}},
		{desc: "io2 iops below minimum", volumeType: "io2", iops: new(int64(99)), expected: []string{invalidIOPS}},
		{desc: "io2 iops at minimum", volumeType: "io2", iops: new(int64(100))},

		{desc: "gp3 iops negative", volumeType: "gp3", iops: new(int64(-1)), expected: []string{invalidIOPS}},
		{desc: "gp3 iops one", volumeType: "gp3", iops: new(int64(1)), expected: []string{invalidIOPS}},
		{desc: "gp3 iops below minimum", volumeType: "gp3", iops: new(int64(2999)), expected: []string{invalidIOPS}},
		{desc: "gp3 iops at minimum", volumeType: "gp3", iops: new(int64(3000))},
		{desc: "gp3 iops zero", volumeType: "gp3", iops: new(int64(0))},
		{desc: "gp3 throughput negative", volumeType: "gp3", throughput: new(int64(-1)), expected: []string{invalidThroughput}},
		{desc: "gp3 throughput one", volumeType: "gp3", throughput: new(int64(1)), expected: []string{invalidThroughput}},
		{desc: "gp3 throughput below minimum", volumeType: "gp3", throughput: new(int64(124)), expected: []string{invalidThroughput}},
		{desc: "gp3 throughput at minimum", volumeType: "gp3", throughput: new(int64(125))},
		{desc: "gp3 throughput zero", volumeType: "gp3", throughput: new(int64(0))},
		{desc: "gp3 low iops and throughput", volumeType: "gp3", iops: new(int64(100)), throughput: new(int64(50)), expected: []string{invalidIOPS, invalidThroughput}},

		{desc: "untyped iops one", iops: new(int64(1)), expected: []string{invalidIOPS}},
		{desc: "untyped iops below minimum", iops: new(int64(2999)), expected: []string{invalidIOPS}},
		{desc: "untyped iops at minimum", iops: new(int64(3000))},
		{desc: "untyped iops zero", iops: new(int64(0))},
		{desc: "untyped throughput one", throughput: new(int64(1)), expected: []string{invalidThroughput}},
		{desc: "untyped throughput below minimum", throughput: new(int64(124)), expected: []string{invalidThroughput}},
		{desc: "untyped throughput at minimum", throughput: new(int64(125))},
		{desc: "untyped throughput zero", throughput: new(int64(0))},

		// The block device mapping carries neither IOPS nor throughput for these types.
		{desc: "gp2 low iops and throughput", volumeType: "gp2", iops: new(int64(1)), throughput: new(int64(1))},
		{desc: "st1 low iops and throughput", volumeType: "st1", iops: new(int64(1)), throughput: new(int64(1))},
		{desc: "sc1 low iops and throughput", volumeType: "sc1", iops: new(int64(1)), throughput: new(int64(1))},
		{desc: "standard low iops and throughput", volumeType: "standard", iops: new(int64(1)), throughput: new(int64(1))},

		{desc: "manager unset unknown type", manager: new(kops.InstanceManager("")), volumeType: "gp4"},
		{desc: "cloud group unknown type", manager: new(kops.InstanceManagerCloudGroup), volumeType: "gp4"},
		{desc: "cloud group io1 low iops", manager: new(kops.InstanceManagerCloudGroup), volumeType: "io1", iops: new(int64(1))},
		{desc: "cloud group gp3 low iops and throughput", manager: new(kops.InstanceManagerCloudGroup), volumeType: "gp3", iops: new(int64(1)), throughput: new(int64(1))},
	}

	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Karpenter: &kops.KarpenterConfig{Enabled: true},
		},
	}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Manager = kops.InstanceManagerKarpenter
			if g.manager != nil {
				ig.Spec.Manager = *g.manager
			}
			ig.Spec.Volumes = []kops.VolumeSpec{
				{
					Device: "/dev/xvdc",
					Size:   20,
				},
				{
					Device:     "/dev/xvdd",
					Size:       20,
					Type:       g.volumeType,
					IOPS:       g.iops,
					Throughput: g.throughput,
				},
			}

			errs := CrossValidateInstanceGroup(ig, cluster, nil, true)
			testErrors(t, g.desc, errs, g.expected)
			if len(errs) != len(g.expected) {
				t.Errorf("expected %d errors, got %d: %v", len(g.expected), len(errs), errs)
			}
		})
	}
}

func TestValidateIGCloudLabels(t *testing.T) {
	grid := []struct {
		label    string
		expected []string
	}{
		{
			label: "k8s.io/cluster-autoscaler/test.example.com",
		},
		{
			label:    "KubernetesCluster",
			expected: []string{"Forbidden::spec.cloudLabels.KubernetesCluster"},
		},
		{
			label: "MyBillingLabel",
		},
		{
			label: "subdomain.domain.tld/foo/bar",
		},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()

		ig.Spec.CloudLabels[g.label] = "placeholder"
		errs := ValidateInstanceGroup(ig, nil, true)
		testErrors(t, g.label, errs, g.expected)
	}
}

func TestIGCloudLabelIsIGName(t *testing.T) {
	grid := []struct {
		label    string
		expected []string
	}{
		{
			label: "some-ig",
		},
		{
			label:    "not-some-ig",
			expected: []string{"Invalid value::spec.cloudLabels.kops.k8s.io/instancegroup"},
		},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()

		ig.Spec.CloudLabels[aws.CloudTagInstanceGroupName] = g.label
		errs := ValidateInstanceGroup(ig, nil, true)
		testErrors(t, g.label, errs, g.expected)
	}
}

func TestValidTaints(t *testing.T) {
	grid := []struct {
		taints        []string
		kubeletTaints []string
		expected      []string
	}{
		{
			taints: []string{
				"nvidia.com/gpu:NoSchedule",
			},
		},
		{
			taints: []string{
				"dedicated=gpu:NoSchedule",
				"dedicated=gpu:PreferNoSchedule",
				"dedicated=gpu:NoExecute",
			},
		},
		{
			// An empty value with "=" is valid.
			taints: []string{
				"node-role.kubernetes.io/control-plane=:NoSchedule",
			},
		},
		{
			taints: []string{
				"nvidia.com/gpu:NoSchedule",
				"nvidia.com/gpu:NoExecute",
			},
		},
		{
			taints: []string{
				"nvidia.com/gpu:NoSchedule",
				"nvidia.com/gpu:NoSchedule",
			},
			expected: []string{"Duplicate value::spec.taints[1]"},
		},
		{
			taints: []string{
				"dedicated=gpu",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"dedicated",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"dedicated=gpu:",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"dedicated=gpu:NoSchedule",
				"dedicated=gpu:Unknown",
			},
			expected: []string{"Invalid value::spec.taints[1]"},
		},
		{
			taints: []string{
				"dedicated=gpu:noschedule",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"not a key=gpu:NoSchedule",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"=gpu:NoSchedule",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"dedicated=not a value:NoSchedule",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			taints: []string{
				"dedicated=gpu=cpu:NoSchedule",
			},
			expected: []string{"Invalid value::spec.taints[0]"},
		},
		{
			kubeletTaints: []string{
				"dedicated:NoSchedule",
				"dedicated=gpu:NoExecute",
			},
		},
		{
			kubeletTaints: []string{
				"dedicated=gpu:NoSchedule",
				"dedicated=gpu",
				"dedicated",
				"dedicated=gpu:Unknown",
			},
			expected: []string{
				"Invalid value::spec.kubelet.taints[1]",
				"Invalid value::spec.kubelet.taints[2]",
				"Invalid value::spec.kubelet.taints[3]",
			},
		},
	}

	for _, g := range grid {
		ig := createMinimalInstanceGroup()

		ig.Spec.Taints = g.taints
		if g.kubeletTaints != nil {
			ig.Spec.Kubelet = &kops.KubeletConfigSpec{Taints: g.kubeletTaints}
		}
		errs := ValidateInstanceGroup(ig, nil, true)
		if len(errs) != len(g.expected) {
			t.Errorf("expected %d errors from %q and %q, got %d: %v", len(g.expected), g.taints, g.kubeletTaints, len(errs), errs)
		}
		testErrors(t, append(g.taints, g.kubeletTaints...), errs, g.expected)
	}
}

func TestCrossValidateNodeTaints(t *testing.T) {
	const controlPlaneTaint = "node-role.kubernetes.io/control-plane"
	grid := []struct {
		label                     string
		role                      kops.InstanceGroupRole
		manager                   kops.InstanceManager
		taints                    []string
		kubeletTaints             []string
		clusterTaints             []string
		clusterControlPlaneTaints []string
		expected                  []string
	}{
		{
			label:  "same key, different effects",
			taints: []string{"a=1:NoSchedule", "a=1:NoExecute", "a=2:PreferNoSchedule"},
		},
		{
			label:    "same key and effect, different values",
			taints:   []string{"a=1:NoSchedule", "a=2:NoSchedule"},
			expected: []string{"Duplicate value::spec.taints[1]"},
		},
		{
			label:    "same key and effect, two forms of the empty value",
			taints:   []string{"a:NoSchedule", "a=:NoSchedule"},
			expected: []string{"Duplicate value::spec.taints[1]"},
		},
		{
			label:         "same taint in the instance group and its kubelet",
			taints:        []string{"a=1:NoSchedule"},
			kubeletTaints: []string{"a=1:NoSchedule", "a=1:NoSchedule"},
		},
		{
			label:         "instance group and its kubelet",
			taints:        []string{"a=1:NoSchedule"},
			kubeletTaints: []string{"b=1:NoSchedule", "a=2:NoSchedule"},
			expected:      []string{"Duplicate value::spec.kubelet.taints[1]"},
		},
		{
			label:         "same taint in the instance group and the cluster",
			taints:        []string{"a=1:NoSchedule"},
			clusterTaints: []string{"a=1:NoSchedule"},
		},
		{
			label:         "instance group and cluster kubelet",
			taints:        []string{"a=1:NoSchedule"},
			clusterTaints: []string{"a=2:NoSchedule"},
			expected:      []string{"Duplicate value::spec.taints[0]"},
		},
		{
			label:         "instance group kubelet and cluster kubelet",
			kubeletTaints: []string{"a=1:NoSchedule"},
			clusterTaints: []string{"a=2:NoSchedule"},
			expected:      []string{"Duplicate value::spec.kubelet.taints[0]"},
		},
		{
			label:                     "cluster control-plane kubelet does not apply to a node group",
			taints:                    []string{"a=1:NoSchedule"},
			clusterControlPlaneTaints: []string{"a=2:NoSchedule"},
		},
		{
			label:                     "control-plane group and cluster control-plane kubelet",
			role:                      kops.InstanceGroupRoleControlPlane,
			taints:                    []string{"a=1:NoSchedule"},
			clusterControlPlaneTaints: []string{"a=2:NoSchedule"},
			expected:                  []string{"Duplicate value::spec.taints[0]"},
		},
		{
			label:                     "cluster kubelet and cluster control-plane kubelet on a control-plane group",
			role:                      kops.InstanceGroupRoleControlPlane,
			clusterTaints:             []string{"a=1:NoSchedule"},
			clusterControlPlaneTaints: []string{"a=2:NoSchedule"},
			expected:                  []string{"Duplicate value::spec.kubelet.taints[0]"},
		},
		{
			label:  "control-plane group repeats the taint that kOps adds",
			role:   kops.InstanceGroupRoleControlPlane,
			taints: []string{controlPlaneTaint + "=:NoSchedule", controlPlaneTaint + "=:NoExecute"},
		},
		{
			label:    "control-plane group and the taint that kOps adds",
			role:     kops.InstanceGroupRoleControlPlane,
			taints:   []string{controlPlaneTaint + ":NoSchedule"},
			expected: []string{"Duplicate value::spec.taints[0]"},
		},
		{
			label:                     "cluster control-plane kubelet and the taint that kOps adds",
			role:                      kops.InstanceGroupRoleControlPlane,
			clusterControlPlaneTaints: []string{controlPlaneTaint + "=true:NoSchedule"},
			expected:                  []string{"Duplicate value::spec.controlPlaneKubelet.taints[0]"},
		},
		{
			label:    "group with several roles and the taint that kOps adds for one of them",
			role:     "APIServer,Etcd",
			taints:   []string{"node-role.kubernetes.io/etcd:NoSchedule"},
			expected: []string{"Duplicate value::spec.taints[0]"},
		},
		{
			label:  "node group with the control-plane taint",
			taints: []string{controlPlaneTaint + ":NoSchedule"},
		},
		{
			label:    "Karpenter group and the taint that kOps adds",
			manager:  kops.InstanceManagerKarpenter,
			taints:   []string{"karpenter.sh/unregistered:NoExecute"},
			expected: []string{"Duplicate value::spec.taints[0]"},
		},
		{
			// Taints that are not valid are reported once, by the check of each taint.
			label:    "taints with no effect",
			taints:   []string{"a", "a=1"},
			expected: []string{"Invalid value::spec.taints[0]", "Invalid value::spec.taints[1]"},
		},
	}

	for _, g := range grid {
		t.Run(g.label, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
				},
			}
			if g.clusterTaints != nil {
				cluster.Spec.Kubelet = &kops.KubeletConfigSpec{Taints: g.clusterTaints}
			}
			if g.clusterControlPlaneTaints != nil {
				cluster.Spec.ControlPlaneKubelet = &kops.KubeletConfigSpec{Taints: g.clusterControlPlaneTaints}
			}

			ig := createMinimalInstanceGroup()
			if g.role != "" {
				ig.Spec.Role = g.role
			}
			ig.Spec.Manager = g.manager
			ig.Spec.Taints = g.taints
			if g.kubeletTaints != nil {
				ig.Spec.Kubelet = &kops.KubeletConfigSpec{Taints: g.kubeletTaints}
			}

			// Keep only the errors about taints: a minimal cluster has other errors.
			var errs field.ErrorList
			for _, err := range CrossValidateInstanceGroup(ig, cluster, nil, true) {
				if strings.Contains(err.Field, "taints") {
					errs = append(errs, err)
				}
			}
			if len(errs) != len(g.expected) {
				t.Errorf("expected %d errors, got %d: %v", len(g.expected), len(errs), errs)
			}
			testErrors(t, g.label, errs, g.expected)
		})
	}
}

func TestIGUpdatePolicy(t *testing.T) {
	const unsupportedValueError = "Unsupported value::spec.updatePolicy"
	for _, test := range []struct {
		label    string
		policy   *string
		expected []string
	}{
		{
			label: "missing",
		},
		{
			label:  "automatic",
			policy: new(kops.UpdatePolicyAutomatic),
		},
		{
			label:  "external",
			policy: new(kops.UpdatePolicyExternal),
		},
		{
			label:    "empty",
			policy:   new(""),
			expected: []string{unsupportedValueError},
		},
		{
			label:    "unknown",
			policy:   new("something-else"),
			expected: []string{unsupportedValueError},
		},
	} {
		ig := createMinimalInstanceGroup()

		t.Run(test.label, func(t *testing.T) {
			ig.Spec.UpdatePolicy = test.policy
			errs := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, test.label, errs, test.expected)
		})
	}
}

func TestValidateInstanceGroupGVisorWorkerOnly(t *testing.T) {
	for _, test := range []struct {
		name     string
		role     kops.InstanceGroupRole
		enabled  *bool
		expected []string
	}{
		{
			name:    "enabled on worker",
			role:    kops.InstanceGroupRoleNode,
			enabled: new(true),
		},
		{
			name:     "enabled on control plane",
			role:     kops.InstanceGroupRoleControlPlane,
			enabled:  new(true),
			expected: []string{"Forbidden::spec.containerd.gvisor"},
		},
		{
			name:     "enabled on apiserver",
			role:     kops.InstanceGroupRoleAPIServer,
			enabled:  new(true),
			expected: []string{"Forbidden::spec.containerd.gvisor"},
		},
		{
			name:     "enabled on bastion",
			role:     kops.InstanceGroupRoleBastion,
			enabled:  new(true),
			expected: []string{"Forbidden::spec.containerd.gvisor"},
		},
		{
			name:    "disabled on apiserver",
			role:    kops.InstanceGroupRoleAPIServer,
			enabled: new(false),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Role = test.role
			ig.Spec.Subnets = []string{"eu-central-1a"}
			ig.Spec.Containerd = &kops.ContainerdConfig{
				GVisor: &kops.GVisorConfig{
					Enabled: test.enabled,
				},
			}

			errs := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, test.name, errs, test.expected)
		})
	}
}

func TestValidInstanceGroup(t *testing.T) {
	grid := []struct {
		IG             *kops.InstanceGroup
		ExpectedErrors []string
		Description    string
	}{
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleControlPlane,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
					Image:   "my-image",
				},
			},
			ExpectedErrors: []string{},
			Description:    "Valid control-plane instance group failed to validate",
		},
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleAPIServer,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
					Image:   "my-image",
				},
			},
			ExpectedErrors: []string{},
			Description:    "Valid API Server instance group failed to validate",
		},
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleNode,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
					Image:   "my-image",
				},
			},
			ExpectedErrors: []string{},
			Description:    "Valid node instance group failed to validate",
		},
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleBastion,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
					Image:   "my-image",
				},
			},
			ExpectedErrors: []string{},
			Description:    "Valid bastion instance group failed to validate",
		},
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleBastion,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
				},
			},
			ExpectedErrors: []string{"Forbidden::spec.image"},
			Description:    "Valid instance group must have image set",
		},
		{
			IG: &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "eu-central-1a",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleControlPlane,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(2)),
					MinSize: new(int32(2)),
					Image:   "my-image",
				},
			},
			ExpectedErrors: []string{
				"Invalid value::spec.minSize",
				"Invalid value::spec.maxSize",
			},
			Description: "Invalid control-plane instance group sizes",
		},
	}
	for _, g := range grid {
		errList := ValidateInstanceGroup(g.IG, nil, true)
		testErrors(t, g.Description, errList, g.ExpectedErrors)
	}
}

func TestValidateInstanceGroupVolumes(t *testing.T) {
	for _, test := range []struct {
		name         string
		volumes      []kops.VolumeSpec
		volumeMounts []kops.VolumeMountSpec
		expected     []string
	}{
		{
			name: "distinct volume devices",
			volumes: []kops.VolumeSpec{
				{Device: "/dev/xvdd", Size: 20},
				{Device: "/dev/xvde", Size: 20},
			},
		},
		{
			name: "duplicate volume device",
			volumes: []kops.VolumeSpec{
				{Device: "/dev/xvdd", Size: 20},
				{Device: "/dev/xvde", Size: 20},
				{Device: "/dev/xvdd", Size: 40},
			},
			expected: []string{"Duplicate value::spec.volumes[2].device"},
		},
		{
			name: "empty volume devices are only reported as required",
			volumes: []kops.VolumeSpec{
				{Size: 20},
				{Size: 20},
			},
			expected: []string{
				"Required value::spec.volumes[0].device",
				"Required value::spec.volumes[1].device",
			},
		},
		{
			name: "distinct volume mounts",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/mnt/b"},
			},
		},
		{
			name: "volume mounts sharing a device",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/b"},
			},
		},
		{
			name: "volume mounts sharing a device with different filesystems",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvde", Filesystem: "xfs", Path: "/mnt/b"},
				{Device: "/dev/xvdd", Filesystem: "xfs", Path: "/mnt/c"},
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/d"},
			},
			expected: []string{"Invalid value::spec.volumeMounts[2].filesystem"},
		},
		{
			name: "volume mounts sharing a device where only some are read-only",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/b", MountOptions: []string{"ro"}},
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/c", MountOptions: []string{"noatime"}},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/mnt/d", MountOptions: []string{"ro"}},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/mnt/e", MountOptions: []string{"noatime", "ro"}},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/mnt/f"},
			},
			expected: []string{
				"Invalid value::spec.volumeMounts[1].mountOptions",
				"Invalid value::spec.volumeMounts[5].mountOptions",
			},
		},
		{
			// A mount that is invalid on its own is not compared with the others.
			name: "volume mounts sharing a device where some filesystems are empty or unsupported",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "zfs", Path: "/mnt/a"},
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/b"},
				{Device: "/dev/xvdd", Path: "/mnt/c"},
				{Device: "/dev/xvdd", Filesystem: "zfs", Path: "/mnt/d"},
				{Device: "/dev/xvdd", Filesystem: "xfs", Path: "/mnt/e"},
			},
			expected: []string{
				"Unsupported value::spec.volumeMounts[0].filesystem",
				"Required value::spec.volumeMounts[2].filesystem",
				"Unsupported value::spec.volumeMounts[2].filesystem",
				"Unsupported value::spec.volumeMounts[3].filesystem",
				"Invalid value::spec.volumeMounts[4].filesystem",
			},
		},
		{
			name: "duplicate volume mount path",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/mnt/a"},
			},
			expected: []string{"Duplicate value::spec.volumeMounts[1].path"},
		},
		{
			// Devices and paths are tracked separately, so a mount path that
			// equals the device of another mount is not a duplicate.
			name: "volume mount path equal to another device",
			volumeMounts: []kops.VolumeMountSpec{
				{Device: "/dev/xvdd", Filesystem: "ext4", Path: "/mnt/a"},
				{Device: "/dev/xvde", Filesystem: "ext4", Path: "/dev/xvdd"},
			},
		},
		{
			name: "empty volume mount devices and paths are only reported as required",
			volumeMounts: []kops.VolumeMountSpec{
				{Filesystem: "ext4"},
				{Filesystem: "ext4"},
			},
			expected: []string{
				"Required value::spec.volumeMounts[0].device",
				"Required value::spec.volumeMounts[0].path",
				"Required value::spec.volumeMounts[1].device",
				"Required value::spec.volumeMounts[1].path",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ig := createMinimalInstanceGroup()
			ig.Spec.Subnets = []string{"eu-central-1a"}
			ig.Spec.Volumes = test.volumes
			ig.Spec.VolumeMounts = test.volumeMounts

			errs := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, test.name, errs, test.expected)
			// testErrors only checks that the expected errors are present.
			if len(errs) != len(test.expected) {
				t.Errorf("expected %d errors, got %d: %v", len(test.expected), len(errs), errs)
			}
		})
	}
}

func createMinimalInstanceGroup() *kops.InstanceGroup {
	ig := &kops.InstanceGroup{
		ObjectMeta: v1.ObjectMeta{
			Name: "some-ig",
		},
		Spec: kops.InstanceGroupSpec{
			CloudLabels: make(map[string]string),
			Role:        "Node",
			MaxSize:     new(int32(1)),
			MinSize:     new(int32(1)),
			Image:       "my-image",
		},
	}
	return ig
}

func TestCrossValidateAPIServerRole(t *testing.T) {
	noneDNSTopology := &kops.TopologySpec{DNS: kops.DNSTypeNone}
	grid := []struct {
		Description    string
		Cluster        *kops.Cluster
		ExpectedErrors int
	}{
		{
			Description: "APIServer role allowed on AWS",
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
				},
			},
			ExpectedErrors: 0,
		},
		{
			Description: "APIServer role allowed on GCE",
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						GCE: &kops.GCESpec{},
					},
				},
			},
			ExpectedErrors: 0,
		},
		{
			Description: "APIServer role forbidden on GCE with dns=None",
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						GCE: &kops.GCESpec{},
					},
					Networking: kops.NetworkingSpec{Topology: noneDNSTopology},
				},
			},
			ExpectedErrors: 0,
		},
		{
			Description: "APIServer role forbidden on AWS with dns=None",
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
					Networking: kops.NetworkingSpec{Topology: noneDNSTopology},
				},
			},
			ExpectedErrors: 1,
		},
		{
			Description: "APIServer role forbidden on DO",
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						DO: &kops.DOSpec{},
					},
				},
			},
			ExpectedErrors: 1,
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			ig := &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "apiserver",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleAPIServer,
					Subnets: []string{"eu-central-1a"},
					MaxSize: new(int32(1)),
					MinSize: new(int32(1)),
					Image:   "my-image",
				},
			}
			g.Cluster.Spec.Networking.Subnets = []kops.ClusterSubnetSpec{
				{Name: "eu-central-1a", Region: "eu-central-1"},
			}
			errs := CrossValidateInstanceGroup(ig, g.Cluster, nil, true)
			if len(errs) != g.ExpectedErrors {
				t.Errorf("expected %d errors, got %d: %v", g.ExpectedErrors, len(errs), errs)
			}
		})
	}
}

func TestValidateInstanceGroupName(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantError bool
	}{
		// Empty is rejected; the validator does not have a special-case bypass.
		// Callers that allow an empty name in a specific branch (e.g. the
		// CAPI synthesis path in kops-controller) must skip the call.
		{name: "empty", input: "", wantError: true},

		// Valid DNS1123 subdomain names.
		{name: "simple", input: "nodes", wantError: false},
		{name: "with hyphen", input: "nodes-us-east-1a", wantError: false},
		{name: "control plane", input: "control-plane-us-east-1a", wantError: false},
		{name: "fqdn style", input: "nodes.example.k8s.local", wantError: false},
		{name: "numeric", input: "nodes1", wantError: false},

		// Path-traversal payloads.
		{name: "parent traversal", input: "..", wantError: true},
		{name: "parent traversal with target", input: "../master-foo", wantError: true},
		{name: "embedded traversal", input: "nodes/../master-foo", wantError: true},
		{name: "forward slash", input: "nodes/foo", wantError: true},
		{name: "backslash", input: "nodes\\foo", wantError: true},
		{name: "absolute path", input: "/etc/passwd", wantError: true},

		// Other invalid DNS1123 subdomain inputs.
		{name: "leading dot", input: ".nodes", wantError: true},
		{name: "trailing dot", input: "nodes.", wantError: true},
		{name: "uppercase", input: "Nodes", wantError: true},
		{name: "whitespace", input: "nodes foo", wantError: true},
		{name: "null byte", input: "nodes\x00", wantError: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateInstanceGroupName(tc.input, field.NewPath("name"))
			if tc.wantError {
				if len(errs) == 0 {
					t.Fatalf("expected errors for input %q, got none", tc.input)
				}
			} else if len(errs) > 0 {
				t.Fatalf("unexpected errors for input %q: %v", tc.input, errs.ToAggregate())
			}
		})
	}
}

func TestValidateInstanceGroupKubeletCgroupDriver(t *testing.T) {
	grid := []struct {
		CgroupDriver   string
		ExpectedErrors []string
	}{
		{CgroupDriver: "", ExpectedErrors: []string{}},
		{CgroupDriver: "systemd", ExpectedErrors: []string{}},
		{CgroupDriver: "cgroupfs", ExpectedErrors: []string{}},
		{CgroupDriver: "cgroup-fs", ExpectedErrors: []string{"Unsupported value::spec.kubelet.cgroupDriver"}},
	}

	for _, g := range grid {
		ig := &kops.InstanceGroup{
			ObjectMeta: v1.ObjectMeta{
				Name: "nodes",
			},
			Spec: kops.InstanceGroupSpec{
				Role: kops.InstanceGroupRoleNode,
				Kubelet: &kops.KubeletConfigSpec{
					CgroupDriver: g.CgroupDriver,
				},
			},
		}
		errs := ValidateInstanceGroup(ig, nil, false)
		testErrors(t, g.CgroupDriver, errs, g.ExpectedErrors)
	}
}

func TestValidateInstanceGroupKubeletPackages(t *testing.T) {
	grid := []struct {
		Description    string
		Packages       *kops.PackagesConfig
		ExpectedErrors []string
	}{
		{
			Description: "valid amd64 package",
			Packages: &kops.PackagesConfig{
				UrlAmd64:  new("https://example.com/amd64/kubelet"),
				HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
			},
			ExpectedErrors: []string{},
		},
		{
			Description: "missing hash",
			Packages: &kops.PackagesConfig{
				UrlAmd64: new("https://example.com/amd64/kubelet"),
			},
			ExpectedErrors: []string{"Required value::spec.kubelet.packages.hashAmd64"},
		},
		{
			Description: "invalid filename",
			Packages: &kops.PackagesConfig{
				UrlAmd64:  new("https://example.com/amd64/kubelet-custom"),
				HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.urlAmd64"},
		},
	}

	for _, g := range grid {
		ig := &kops.InstanceGroup{
			ObjectMeta: v1.ObjectMeta{
				Name: "nodes",
			},
			Spec: kops.InstanceGroupSpec{
				Role: kops.InstanceGroupRoleNode,
				Kubelet: &kops.KubeletConfigSpec{
					Packages: g.Packages,
				},
			},
		}
		errs := ValidateInstanceGroup(ig, nil, false)
		testErrors(t, g.Description, errs, g.ExpectedErrors)
	}
}

func TestCrossValidateGCEAdditionalUserData(t *testing.T) {
	grid := []struct {
		Description      string
		UseStartupScript *bool
		ExpectedErrors   []string
	}{
		{
			Description:    "nil useStartupScript falls back to user-data when additionalUserData is set",
			ExpectedErrors: []string{},
		},
		{
			Description:      "explicit useStartupScript=false allows additionalUserData",
			UseStartupScript: new(false),
			ExpectedErrors:   []string{},
		},
		{
			Description:      "explicit useStartupScript=true forbids additionalUserData",
			UseStartupScript: new(true),
			ExpectedErrors:   []string{"Forbidden::spec.additionalUserData"},
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			cluster := &kops.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "test.example.com",
				},
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						GCE: &kops.GCESpec{
							UseStartupScript: g.UseStartupScript,
						},
					},
					Networking: kops.NetworkingSpec{
						Subnets: []kops.ClusterSubnetSpec{
							{Name: "us-central1"},
						},
					},
				},
			}
			ig := &kops.InstanceGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "nodes",
				},
				Spec: kops.InstanceGroupSpec{
					Role:    kops.InstanceGroupRoleNode,
					Image:   "ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20261105",
					Subnets: []string{"us-central1"},
					AdditionalUserData: []kops.UserData{
						{
							Name:    "custom.sh",
							Type:    "text/x-shellscript",
							Content: "#!/bin/bash\necho hello\n",
						},
					},
				},
			}
			errs := CrossValidateInstanceGroup(ig, cluster, nil, false)
			testErrors(t, g.Description, errs, g.ExpectedErrors)
		})
	}
}

// TestValidateInstanceGroupCompositeRoles covers spec.role as a list: which combinations are
// allowed, and the feature flag that gates them.
func TestValidateInstanceGroupCompositeRoles(t *testing.T) {
	grid := []struct {
		Description    string
		Role           kops.InstanceGroupRole
		FeatureFlag    bool
		ExpectedErrors []string
	}{
		{
			Description: "single role needs no feature flag",
			Role:        kops.InstanceGroupRoleAPIServer,
		},
		{
			Description:    "composite role requires the feature flag",
			Role:           "APIServer,Scheduler",
			ExpectedErrors: []string{"Forbidden::spec.role"},
		},
		{
			Description: "composite role with the feature flag",
			Role:        "APIServer,Scheduler",
			FeatureFlag: true,
		},
		{
			Description: "API server with kube-controller-manager",
			Role:        "APIServer,KubeControllerManager",
			FeatureFlag: true,
		},
		{
			Description: "API server with etcd",
			Role:        "APIServer,Etcd",
			FeatureFlag: true,
		},
		{
			Description: "ordering does not matter",
			Role:        "Scheduler,APIServer",
			FeatureFlag: true,
		},
		{
			// Duplicates collapse to a single role, so this is not composite at all.
			Description: "duplicate role is not composite",
			Role:        "APIServer,APIServer",
		},
		{
			Description:    "Node does not combine",
			Role:           "Node,Scheduler",
			FeatureFlag:    true,
			ExpectedErrors: []string{"Forbidden::spec.role"},
		},
		{
			Description:    "Bastion does not combine",
			Role:           "Bastion,APIServer",
			FeatureFlag:    true,
			ExpectedErrors: []string{"Forbidden::spec.role"},
		},
		{
			// ControlPlane already means every control-plane component.
			Description:    "ControlPlane does not combine",
			Role:           "ControlPlane,Etcd",
			FeatureFlag:    true,
			ExpectedErrors: []string{"Forbidden::spec.role"},
		},
		{
			Description:    "unrecognised role is reported",
			Role:           "APIServer,Nonsense",
			FeatureFlag:    true,
			ExpectedErrors: []string{"Unsupported value::spec.role"},
		},
		{
			// Much of kOps matches a single-role value as a whole string, so a stray space
			// would leave the group with no recognised role.
			Description:    "trailing space is rejected",
			Role:           "APIServer ",
			ExpectedErrors: []string{"Invalid value::spec.role"},
		},
		{
			Description:    "space after the separator is rejected",
			Role:           "APIServer, Scheduler",
			FeatureFlag:    true,
			ExpectedErrors: []string{"Invalid value::spec.role"},
		},
		{
			Description:    "trailing separator is rejected",
			Role:           "APIServer,",
			ExpectedErrors: []string{"Invalid value::spec.role"},
		},
		{
			Description:    "empty role is still required",
			Role:           "",
			ExpectedErrors: []string{"Required value::spec.role"},
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			if g.FeatureFlag {
				featureflag.ParseFlags("+ExperimentalRoles")
				defer featureflag.ParseFlags("-ExperimentalRoles")
			}

			ig := createMinimalInstanceGroup()
			ig.Spec.Role = g.Role
			// A control-plane group has extra requirements of its own, which are not what this
			// test is about.
			ig.Spec.Subnets = []string{"subnet-1"}

			errList := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, g.Description, errList, g.ExpectedErrors)
		})
	}
}

func TestValidateServices(t *testing.T) {
	grid := []struct {
		Description    string
		Role           kops.InstanceGroupRole
		Services       []kops.WellKnownService
		FeatureFlag    bool
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Description: "unset is allowed without the feature flag",
			Role:        kops.InstanceGroupRoleAPIServer,
		},
		{
			Description:    "rejected without the feature flag",
			Role:           kops.InstanceGroupRoleAPIServer,
			Services:       []kops.WellKnownService{kops.WellKnownServiceKubeAPIServerExternal},
			ExpectedErrors: []string{"Forbidden::spec.services"},
			ExpectedDetail: "ExperimentalRoles",
		},
		{
			Description:    "explicitly empty list is also rejected without the feature flag",
			Role:           kops.InstanceGroupRoleScheduler,
			Services:       []kops.WellKnownService{},
			ExpectedErrors: []string{"Forbidden::spec.services"},
			ExpectedDetail: "ExperimentalRoles",
		},
		{
			Description: "API server serving both endpoints",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
			Services: []kops.WellKnownService{
				kops.WellKnownServiceKubeAPIServerExternal,
				kops.WellKnownServiceKubeAPIServerInternal,
			},
		},
		{
			Description: "internal only, the shape a split control plane needs",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
			Services: []kops.WellKnownService{
				kops.WellKnownServiceKubeAPIServerInternal,
				kops.WellKnownServiceKopsController,
			},
		},
		{
			Description: "etcd serving etcd",
			Role:        kops.InstanceGroupRoleEtcd,
			FeatureFlag: true,
			Services:    []kops.WellKnownService{kops.WellKnownServiceEtcdMain},
		},
		{
			Description: "explicitly serving nothing",
			Role:        kops.InstanceGroupRoleScheduler,
			FeatureFlag: true,
			Services:    []kops.WellKnownService{},
		},
		{
			Description:    "unknown service",
			Role:           kops.InstanceGroupRoleAPIServer,
			FeatureFlag:    true,
			Services:       []kops.WellKnownService{"not-a-service"},
			ExpectedErrors: []string{"Unsupported value::spec.services[0]"},
		},
		{
			Description: "duplicate service",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
			Services: []kops.WellKnownService{
				kops.WellKnownServiceKubeAPIServerInternal,
				kops.WellKnownServiceKubeAPIServerInternal,
			},
			ExpectedErrors: []string{"Duplicate value::spec.services[1]"},
		},
		{
			Description:    "etcd group cannot serve the API server",
			Role:           kops.InstanceGroupRoleEtcd,
			FeatureFlag:    true,
			Services:       []kops.WellKnownService{kops.WellKnownServiceKubeAPIServerInternal},
			ExpectedErrors: []string{"Forbidden::spec.services[0]"},
		},
		{
			Description:    "API server group cannot serve etcd it does not run",
			Role:           kops.InstanceGroupRoleAPIServer,
			FeatureFlag:    true,
			Services:       []kops.WellKnownService{kops.WellKnownServiceEtcdMain},
			ExpectedErrors: []string{"Forbidden::spec.services[0]"},
		},
		{
			Description:    "node cannot serve kops-controller",
			Role:           kops.InstanceGroupRoleNode,
			FeatureFlag:    true,
			Services:       []kops.WellKnownService{kops.WellKnownServiceKopsController},
			ExpectedErrors: []string{"Forbidden::spec.services[0]"},
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			if g.FeatureFlag {
				featureflag.ParseFlags("+ExperimentalRoles")
				defer featureflag.ParseFlags("-ExperimentalRoles")
			}

			ig := createMinimalInstanceGroup()
			ig.Spec.Role = g.Role
			ig.Spec.Services = g.Services

			errList := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, g.Description, errList, g.ExpectedErrors)
			if g.ExpectedDetail != "" {
				if agg := errList.ToAggregate(); agg == nil || !strings.Contains(agg.Error(), g.ExpectedDetail) {
					t.Errorf("expected error detail containing %q, got %v", g.ExpectedDetail, errList)
				}
			}
		})
	}
}

func TestValidateComponents(t *testing.T) {
	grid := []struct {
		Description    string
		Role           kops.InstanceGroupRole
		Components     []kops.ClusterComponent
		FeatureFlag    bool
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Description: "unset is fine without the feature flag",
			Role:        kops.InstanceGroupRoleAPIServer,
		},
		{
			Description:    "rejected without the feature flag",
			Role:           kops.InstanceGroupRoleAPIServer,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsController},
			ExpectedErrors: []string{"Forbidden::spec.components"},
			ExpectedDetail: "ExperimentalRoles",
		},
		{
			Description:    "explicitly empty list is also rejected without the feature flag",
			Role:           kops.InstanceGroupRoleAPIServer,
			Components:     []kops.ClusterComponent{},
			ExpectedErrors: []string{"Forbidden::spec.components"},
			ExpectedDetail: "ExperimentalRoles",
		},
		{
			Description: "the internal API server group hosts the cluster components",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
			Components: []kops.ClusterComponent{
				kops.ClusterComponentCloudControllerManager,
				kops.ClusterComponentKopsController,
				kops.ClusterComponentKopsChannel,
				kops.ClusterComponentCertManager,
				kops.ClusterComponentCAPIManager,
			},
		},
		{
			Description: "unset is fine",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
		},
		{
			Description:    "unknown component",
			Role:           kops.InstanceGroupRoleAPIServer,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{"not-a-component"},
			ExpectedErrors: []string{"Unsupported value::spec.components[0]"},
		},
		{
			Description: "duplicate component",
			Role:        kops.InstanceGroupRoleAPIServer,
			FeatureFlag: true,
			Components: []kops.ClusterComponent{
				kops.ClusterComponentKopsController,
				kops.ClusterComponentKopsController,
			},
			ExpectedErrors: []string{"Duplicate value::spec.components[1]"},
		},
		{
			Description:    "worker nodes cannot host cluster components",
			Role:           kops.InstanceGroupRoleNode,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsController},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
		{
			Description:    "bastions cannot host cluster components",
			Role:           kops.InstanceGroupRoleBastion,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsChannel},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
		{
			Description:    "an etcd group has no API server for the components to talk to",
			Role:           kops.InstanceGroupRoleEtcd,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentCloudControllerManager},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
		{
			Description:    "a scheduler group has no API server for the components to talk to",
			Role:           kops.InstanceGroupRoleScheduler,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsController},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
		{
			Description:    "the scheduler taint on an API server and scheduler group repels kops-controller",
			Role:           kops.InstanceGroupRoleAPIServer + kops.RoleSeparator + kops.InstanceGroupRoleScheduler,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsController},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
		{
			Description:    "the controller-manager taint on an API server and controller-manager group repels kops-controller",
			Role:           kops.InstanceGroupRoleAPIServer + kops.RoleSeparator + kops.InstanceGroupRoleKubeControllerManager,
			FeatureFlag:    true,
			Components:     []kops.ClusterComponent{kops.ClusterComponentKopsController},
			ExpectedErrors: []string{"Forbidden::spec.components"},
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			if g.FeatureFlag {
				featureflag.ParseFlags("+ExperimentalRoles")
				defer featureflag.ParseFlags("-ExperimentalRoles")
			}

			ig := createMinimalInstanceGroup()
			ig.Spec.Role = g.Role
			ig.Spec.Components = g.Components

			errList := ValidateInstanceGroup(ig, nil, true)
			testErrors(t, g.Description, errList, g.ExpectedErrors)
			if g.ExpectedDetail != "" {
				if agg := errList.ToAggregate(); agg == nil || !strings.Contains(agg.Error(), g.ExpectedDetail) {
					t.Errorf("expected error detail containing %q, got %v", g.ExpectedDetail, errList)
				}
			}
		})
	}
}

// TestValidateInstanceGroupRoleCombinationsCloud covers the cloud gate directly, including the
// GCE case that is accepted. The end-to-end GCE path is covered by the update_cluster
// integration tests.
func TestValidateInstanceGroupRoleCombinationsCloud(t *testing.T) {
	grid := []struct {
		Description string
		Cloud       kops.CloudProviderID
		Role        kops.InstanceGroupRole
		ExpectError bool
	}{
		{
			Description: "composite role on GCE",
			Cloud:       kops.CloudProviderGCE,
			Role:        "APIServer,Scheduler",
		},
		{
			Description: "composite role on AWS",
			Cloud:       kops.CloudProviderAWS,
			Role:        "APIServer,Scheduler",
			ExpectError: true,
		},
		{
			Description: "composite role on Azure",
			Cloud:       kops.CloudProviderAzure,
			Role:        "APIServer,KubeControllerManager",
			ExpectError: true,
		},
		{
			Description: "single role on AWS is unaffected",
			Cloud:       kops.CloudProviderAWS,
			Role:        kops.InstanceGroupRoleAPIServer,
		},
		{
			Description: "duplicate role is not composite",
			Cloud:       kops.CloudProviderAWS,
			Role:        "APIServer,APIServer",
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			cluster := &kops.Cluster{}
			switch g.Cloud {
			case kops.CloudProviderGCE:
				cluster.Spec.CloudProvider.GCE = &kops.GCESpec{}
			case kops.CloudProviderAWS:
				cluster.Spec.CloudProvider.AWS = &kops.AWSSpec{}
			case kops.CloudProviderAzure:
				cluster.Spec.CloudProvider.Azure = &kops.AzureSpec{}
			}

			ig := createMinimalInstanceGroup()
			ig.Spec.Role = g.Role

			err := validateInstanceGroupRoleCombinations(cluster, []*kops.InstanceGroup{ig})
			if g.ExpectError && err == nil {
				t.Errorf("expected an error for %s on %s", g.Role, g.Cloud)
			}
			if !g.ExpectError && err != nil {
				t.Errorf("unexpected error for %s on %s: %v", g.Role, g.Cloud, err)
			}
		})
	}
}
