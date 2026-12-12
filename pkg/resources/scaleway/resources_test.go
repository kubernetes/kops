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

package scaleway

import (
	"net"
	"slices"
	"testing"

	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	"k8s.io/kops/pkg/resources"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway"
)

func TestDumpServer(t *testing.T) {
	pubIP := &instance.ServerIP{Address: net.ParseIP("203.0.113.1")}
	privIP := "10.0.0.1"

	servers := []*instance.Server{
		{PublicIPs: []*instance.ServerIP{nil, pubIP}, PrivateIP: &privIP},
		{PublicIP: pubIP, PrivateIP: &privIP},
	}

	for _, vm := range servers {
		vm.ID = "server-id"
		vm.Tags = []string{scaleway.TagNameRolePrefix + "=Bastion"}

		d, err := resources.BuildDump(t.Context(), nil, map[string]*resources.Resource{
			"vm": {Dumper: dumpServer, Obj: vm},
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
			!slices.Equal(got.Roles, []string{"Bastion"}) {
			t.Fatalf("dumped instance = %+v, want server-id with 10.0.0.1, 203.0.113.1, role Bastion", got)
		}
	}
}
