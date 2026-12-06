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

package gcetasks

import "testing"

func TestSubnetURLUsesSubnetRegion(t *testing.T) {
	tests := []struct {
		name           string
		subnetRegion   *string
		fallbackRegion string
		want           string
	}{
		{
			name:           "explicit region overrides fallback",
			subnetRegion:   new("us-east1"),
			fallbackRegion: "us-central1",
			want:           "https://www.googleapis.com/compute/v1/projects/my-proj/regions/us-east1/subnetworks/sn-east",
		},
		{
			name:           "nil region falls back to cluster region",
			subnetRegion:   nil,
			fallbackRegion: "us-central1",
			want:           "https://www.googleapis.com/compute/v1/projects/my-proj/regions/us-central1/subnetworks/sn-east",
		},
		{
			name:           "empty region falls back to cluster region",
			subnetRegion:   new(""),
			fallbackRegion: "us-central1",
			want:           "https://www.googleapis.com/compute/v1/projects/my-proj/regions/us-central1/subnetworks/sn-east",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &Subnet{
				Name:   new("sn-east"),
				Region: tc.subnetRegion,
			}
			if got := s.URL("my-proj", tc.fallbackRegion); got != tc.want {
				t.Errorf("URL() = %q, want %q", got, tc.want)
			}
		})
	}
}
