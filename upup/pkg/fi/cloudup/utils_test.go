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

package cloudup

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gcemock "k8s.io/kops/cloudmock/gce"
	api "k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

func TestBuildCloudGCEMultiRegion(t *testing.T) {
	gcemock.InstallMockGCECloud("us-west1", "testproject")

	cluster := &api.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
		Spec: api.ClusterSpec{
			CloudProvider: api.CloudProviderSpec{GCE: &api.GCESpec{Project: "testproject"}},
			Networking: api.NetworkingSpec{
				Subnets: []api.ClusterSubnetSpec{
					{Name: "us-west1", Region: "us-west1"},
					{Name: "us-central1", Region: "us-central1"},
					{Name: "us-east1", Region: "us-east1"},
				},
			},
		},
	}

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("BuildCloud() error = %v", err)
	}
	gceCloud := cloud.(gce.GCECloud)
	if got := gceCloud.Region(); got != "us-west1" {
		t.Errorf("Region() = %q, want %q", got, "us-west1")
	}
	wantRegions := []string{"us-west1", "us-central1", "us-east1"}
	if got := gceCloud.Regions(); !slices.Equal(got, wantRegions) {
		t.Errorf("Regions() = %v, want %v", got, wantRegions)
	}
}
