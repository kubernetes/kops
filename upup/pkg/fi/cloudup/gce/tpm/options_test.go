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

package gcetpm

import "testing"

func TestTPMVerifierOptionsIsZoneAllowed(t *testing.T) {
	tests := []struct {
		name string
		opts TPMVerifierOptions
		zone string
		want bool
	}{
		{
			name: "single region matches",
			opts: TPMVerifierOptions{Region: "us-central1"},
			zone: "https://www.googleapis.com/compute/v1/projects/p/zones/us-central1-a",
			want: true,
		},
		{
			name: "single region rejects other region",
			opts: TPMVerifierOptions{Region: "us-central1"},
			zone: "us-east1-b",
			want: false,
		},
		{
			name: "multi region matches secondary region",
			opts: TPMVerifierOptions{Region: "us-central1", Regions: []string{"us-central1", "us-east1", "us-west1"}},
			zone: "https://www.googleapis.com/compute/v1/projects/p/zones/us-west1-c",
			want: true,
		},
		{
			name: "multi region rejects excluded region",
			opts: TPMVerifierOptions{Region: "us-central1", Regions: []string{"us-central1", "us-east1"}},
			zone: "us-east4-a",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.opts.IsZoneAllowed(tc.zone); got != tc.want {
				t.Errorf("IsZoneAllowed(%q) = %v, want %v", tc.zone, got, tc.want)
			}
		})
	}
}
