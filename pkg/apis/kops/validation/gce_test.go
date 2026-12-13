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
