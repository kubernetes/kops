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

package openstack

import (
	"slices"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"k8s.io/kops/pkg/resources"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack"
)

func TestDumpInstance(t *testing.T) {
	vm := servers.Server{
		ID: "uuid",
		Metadata: map[string]string{
			"KopsRole":               "ControlPlane",
			openstack.TagKopsNetwork: "nodes",
		},
		Addresses: map[string]any{
			"nodes": []any{
				nil,
				map[string]any{"addr": "10.0.0.1", "OS-EXT-IPS:type": "fixed"},
				map[string]any{"addr": "203.0.113.1", "OS-EXT-IPS:type": "floating"},
			},
			"other": []any{
				map[string]any{"addr": "10.1.1.1"},
			},
		},
	}

	d, err := resources.BuildDump(t.Context(), nil, map[string]*resources.Resource{
		"vm": {Dumper: dumpInstance, Obj: vm},
	})
	if err != nil {
		t.Fatalf("BuildDump() unexpected error: %v", err)
	}
	if len(d.Instances) != 1 {
		t.Fatalf("len(Instances) = %d, want 1", len(d.Instances))
	}
	got := d.Instances[0]
	if got.Name != vm.ID ||
		!slices.Equal(got.PrivateAddresses, []string{"10.0.0.1"}) ||
		!slices.Equal(got.PublicAddresses, []string{"203.0.113.1"}) ||
		!slices.Equal(got.Roles, []string{"ControlPlane"}) {
		t.Fatalf("dumped instance = %+v, want uuid with 10.0.0.1, 203.0.113.1, role ControlPlane", got)
	}
}
