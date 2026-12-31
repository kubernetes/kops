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

package validation

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kops/cloudmock/aws/mockec2"
	mockgce "k8s.io/kops/cloudmock/gce"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
)

func TestGCEValidateNestedVirtualization(t *testing.T) {
	gceCluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				GCE: &kops.GCESpec{},
			},
			Networking: kops.NetworkingSpec{
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "us-central1", Region: "us-central1", Type: kops.SubnetTypePublic},
				},
			},
		},
	}

	gceIG := &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
		Spec: kops.InstanceGroupSpec{
			Role:                 kops.InstanceGroupRoleNode,
			MachineType:          "n2-standard-4",
			Image:                "ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20240423",
			MinSize:              new(int32(1)),
			MaxSize:              new(int32(2)),
			Subnets:              []string{"us-central1"},
			Zones:                []string{"us-central1-a"},
			NestedVirtualization: new(true),
		},
	}

	t.Run("GCE allows nestedVirtualization", func(t *testing.T) {
		gceCloud := mockgce.InstallMockGCECloud("us-central1", "test-project")
		if errs := CrossValidateInstanceGroup(gceIG, gceCluster, gceCloud, true); len(errs) > 0 {
			t.Errorf("unexpected validation errors: %v", errs)
		}
		if errs := CrossValidateInstanceGroup(gceIG, gceCluster, nil, true); len(errs) > 0 {
			t.Errorf("unexpected validation errors with nil cloud: %v", errs)
		}
	})

	t.Run("non-GCE cloud rejected", func(t *testing.T) {
		awsCluster := &kops.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "aws.example.com"},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
				Networking: kops.NetworkingSpec{
					Subnets: []kops.ClusterSubnetSpec{
						{Name: "us-east-1a", Zone: "us-east-1a", Type: kops.SubnetTypePublic},
					},
				},
			},
		}
		ig := &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
			Spec: kops.InstanceGroupSpec{
				Role:                 kops.InstanceGroupRoleNode,
				MachineType:          "t3.medium",
				MinSize:              new(int32(1)),
				MaxSize:              new(int32(2)),
				Subnets:              []string{"us-east-1a"},
				NestedVirtualization: new(true),
			},
		}

		errs := CrossValidateInstanceGroup(ig, awsCluster, nil, true)
		foundNil := 0
		for _, err := range errs {
			if err.Field == "spec.nestedVirtualization" {
				foundNil++
			}
		}
		if foundNil != 1 {
			t.Errorf("CrossValidateInstanceGroup(nil cloud) expected 1 spec.nestedVirtualization error, got %d (%v)", foundNil, errs)
		}

		awsCloud := awsup.BuildMockAWSCloud("us-east-1", "a")
		awsCloud.MockEC2 = &mockec2.MockEC2{}
		cloudErrs := CrossValidateInstanceGroup(ig, awsCluster, awsCloud, true)
		foundCloud := 0
		for _, err := range cloudErrs {
			if err.Field == "spec.nestedVirtualization" {
				foundCloud++
			}
		}
		if foundCloud != 1 {
			t.Errorf("CrossValidateInstanceGroup(AWSCloud) expected 1 spec.nestedVirtualization error, got %d (%v)", foundCloud, cloudErrs)
		}
	})
}

func buildMultiRegionGCECluster() *kops.Cluster {
	return &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
		Spec: kops.ClusterSpec{
			Channel:           "stable",
			KubernetesVersion: "1.35.0",
			ConfigStore:       kops.ConfigStoreSpec{Base: "gs://test-state"},
			CloudProvider:     kops.CloudProviderSpec{GCE: &kops.GCESpec{Project: "test-proj"}},
			API:               kops.APISpec{DNS: &kops.DNSAccessSpec{}},
			Networking: kops.NetworkingSpec{
				PodCIDR:               "100.96.0.0/11",
				ServiceClusterIPRange: "100.64.0.0/13",
				Cilium:                &kops.CiliumNetworkingSpec{},
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "us-central1", Region: "us-central1", Type: kops.SubnetTypePrivate},
					{Name: "us-east1", Region: "us-east1", Type: kops.SubnetTypePrivate},
				},
			},
			EtcdClusters: []kops.EtcdClusterSpec{
				{Name: "main", Members: []kops.EtcdMemberSpec{{Name: "a", InstanceGroup: new("cp-a")}}},
				{Name: "events", Members: []kops.EtcdMemberSpec{{Name: "a", InstanceGroup: new("cp-a")}}},
			},
		},
	}
}

func TestValidateClusterGCEMultiRegion(t *testing.T) {
	c := buildMultiRegionGCECluster()
	if errs := newValidateCluster(c, false); len(errs) != 0 {
		t.Errorf("newValidateCluster(multi-region GCE) failed: %v", errs)
	}

	// Non-GCE regional cloud (Azure) must still reject multi-region subnets.
	az := buildMultiRegionGCECluster()
	az.Spec.CloudProvider = kops.CloudProviderSpec{Azure: &kops.AzureSpec{SubscriptionID: "sub"}}
	az.Spec.Networking.Subnets[0].Region = "eastus"
	az.Spec.Networking.Subnets[1].Region = "westus"
	errs := newValidateCluster(az, false)
	foundRegionErr := false
	for _, err := range errs {
		if err.Type == field.ErrorTypeForbidden && err.Field == "spec.networking.subnets[1].region" {
			foundRegionErr = true
			break
		}
	}
	if !foundRegionErr {
		t.Errorf("expected Forbidden error on spec.networking.subnets[1].region for multi-region Azure cluster, got: %v", errs)
	}
}

func TestCrossValidateInstanceGroupGCEMultiRegion(t *testing.T) {
	c := buildMultiRegionGCECluster()

	baseIG := func(name string, role kops.InstanceGroupRole, subnets []string, zones ...string) *kops.InstanceGroup {
		return &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kops.InstanceGroupSpec{
				Role:        role,
				Image:       "ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20250101",
				MachineType: "n4-standard-4",
				MinSize:     new(int32(1)),
				MaxSize:     new(int32(1)),
				Subnets:     subnets,
				Zones:       zones,
			},
		}
	}

	hasFieldErr := func(errs field.ErrorList, errType field.ErrorType, fieldPath string) bool {
		for _, err := range errs {
			if err.Type == errType && err.Field == fieldPath {
				return true
			}
		}
		return false
	}

	if errs := CrossValidateInstanceGroup(baseIG("nodes-east", kops.InstanceGroupRoleNode, []string{"us-east1"}, "us-east1-b"), c, nil, false); len(errs) != 0 {
		t.Errorf("valid worker IG in secondary region failed: %v", errs)
	}
	if errs := CrossValidateInstanceGroup(baseIG("nodes-bad", kops.InstanceGroupRoleNode, []string{"us-east1"}, "us-central1-a"), c, nil, false); !hasFieldErr(errs, field.ErrorTypeInvalid, "spec.zones[0]") {
		t.Errorf("expected Invalid error on spec.zones[0], got: %v", errs)
	}
	if errs := CrossValidateInstanceGroup(baseIG("nodes-multi-subnet", kops.InstanceGroupRoleNode, []string{"us-central1", "us-east1"}, "us-east1-b"), c, nil, false); !hasFieldErr(errs, field.ErrorTypeTooMany, "spec.subnets") {
		t.Errorf("expected TooMany error on spec.subnets, got: %v", errs)
	}
	for _, tc := range []struct {
		name string
		role kops.InstanceGroupRole
	}{
		{name: "cp-east", role: kops.InstanceGroupRoleControlPlane},
		{name: "api-east", role: kops.InstanceGroupRoleAPIServer},
		{name: "etcd-east", role: kops.InstanceGroupRoleEtcd},
	} {
		if errs := CrossValidateInstanceGroup(baseIG(tc.name, tc.role, []string{"us-east1"}, "us-east1-b"), c, nil, false); !hasFieldErr(errs, field.ErrorTypeForbidden, "spec.subnets[0]") {
			t.Errorf("%s: expected Forbidden error on spec.subnets[0], got: %v", tc.name, errs)
		}
	}
}

func TestGCEValidateInstanceGroupNetworkOptions(t *testing.T) {
	c := buildMultiRegionGCECluster()
	newIG := func(gceSpec *kops.GCEInstanceGroupSpec) *kops.InstanceGroup {
		return &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
			Spec: kops.InstanceGroupSpec{
				Role:        kops.InstanceGroupRoleNode,
				Image:       "ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20250101",
				MachineType: "c4-standard-48",
				MinSize:     new(int32(1)),
				MaxSize:     new(int32(1)),
				Subnets:     []string{"us-central1"},
				Zones:       []string{"us-central1-a"},
				GCE:         gceSpec,
			},
		}
	}

	tests := []struct {
		name           string
		gceSpec        *kops.GCEInstanceGroupSpec
		expectedErrors []string
	}{
		{
			name:    "valid GVNIC and TIER_1",
			gceSpec: &kops.GCEInstanceGroupSpec{NicType: new("GVNIC"), TotalEgressBandwidthTier: new("TIER_1")},
		},
		{
			name:    "valid IDPF and DEFAULT",
			gceSpec: &kops.GCEInstanceGroupSpec{NicType: new("IDPF"), TotalEgressBandwidthTier: new("DEFAULT")},
		},
		{
			name:           "invalid nicType",
			gceSpec:        &kops.GCEInstanceGroupSpec{NicType: new("UNKNOWN")},
			expectedErrors: []string{"Unsupported value::spec.gce.nicType"},
		},
		{
			name:           "invalid totalEgressBandwidthTier",
			gceSpec:        &kops.GCEInstanceGroupSpec{TotalEgressBandwidthTier: new("TIER_2")},
			expectedErrors: []string{"Unsupported value::spec.gce.totalEgressBandwidthTier"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := CrossValidateInstanceGroup(newIG(tc.gceSpec), c, nil, false)
			testErrors(t, tc.name, errs, tc.expectedErrors)
		})
	}

	t.Run("non-GCE cloud rejected", func(t *testing.T) {
		awsCluster := &kops.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "aws.example.com"},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
				Networking: kops.NetworkingSpec{
					Subnets: []kops.ClusterSubnetSpec{{Name: "us-east-1a", Zone: "us-east-1a", Type: kops.SubnetTypePublic}},
				},
			},
		}
		ig := &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
			Spec: kops.InstanceGroupSpec{
				Role:        kops.InstanceGroupRoleNode,
				MachineType: "t3.medium",
				MinSize:     new(int32(1)),
				MaxSize:     new(int32(1)),
				Subnets:     []string{"us-east-1a"},
				GCE:         &kops.GCEInstanceGroupSpec{NicType: new("GVNIC")},
			},
		}
		errs := CrossValidateInstanceGroup(ig, awsCluster, nil, false)
		testErrors(t, "non-GCE", errs, []string{"Forbidden::spec.gce"})
	})
}
