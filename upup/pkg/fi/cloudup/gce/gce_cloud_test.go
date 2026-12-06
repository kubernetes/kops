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

package gce_test

import (
	"context"
	"slices"
	"testing"

	compute "google.golang.org/api/compute/v1"
	gcemock "k8s.io/kops/cloudmock/gce"
	gceup "k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

type multiRegionCompute struct {
	gceup.ComputeClient
	zones []*compute.Zone
}

func (m multiRegionCompute) Zones() gceup.ZoneClient { return fakeZones{zones: m.zones} }

type fakeZones struct{ zones []*compute.Zone }

func (f fakeZones) List(_ context.Context, _ string) ([]*compute.Zone, error) { return f.zones, nil }

type multiRegionCloud struct {
	gceup.GCECloud
	compute gceup.ComputeClient
}

func (m multiRegionCloud) Compute() gceup.ComputeClient { return m.compute }

func TestGetZonesMultiRegion(t *testing.T) {
	base := gcemock.InstallMockGCECloud("us-central1", "testproject")
	cloud := multiRegionCloud{
		GCECloud: base.WithRegions([]string{"us-central1", "us-east1"}),
		compute: multiRegionCompute{
			ComputeClient: base.Compute(),
			zones: []*compute.Zone{
				{Name: "us-central1-a", Region: "https://www.googleapis.com/compute/v1/projects/testproject/regions/us-central1"},
				{Name: "us-east1-b", Region: "https://www.googleapis.com/compute/v1/projects/testproject/regions/us-east1"},
				{Name: "us-east4-a", Region: "https://www.googleapis.com/compute/v1/projects/testproject/regions/us-east4"},
			},
		},
	}

	got, err := gceup.GetZones(cloud)
	if err != nil {
		t.Fatalf("GetZones() error = %v", err)
	}
	slices.Sort(got)
	want := []string{"us-central1-a", "us-east1-b"}
	if !slices.Equal(got, want) {
		t.Errorf("GetZones() = %v, want %v", got, want)
	}
}
