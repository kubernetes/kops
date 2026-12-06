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

import (
	"testing"

	compute "google.golang.org/api/compute/v1"
	gcemock "k8s.io/kops/cloudmock/gce"
	"k8s.io/kops/upup/pkg/fi"
)

func TestForwardingRuleUpdatesGlobalAccessInPlace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial bool
		desired *bool
		want    bool
	}{
		{name: "enable", desired: new(true), want: true},
		{name: "disable", initial: true, desired: new(false)},
		{name: "leave unmanaged", initial: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const name = "api"
			const id = 42
			cloud := gcemock.InstallMockGCECloud("us-test1", "forwarding-rule-update")
			client := cloud.Compute().ForwardingRules()
			if _, err := client.Insert(t.Context(), cloud.Project(), cloud.Region(), &compute.ForwardingRule{
				Name:                name,
				Id:                  id,
				IPProtocol:          "TCP",
				LoadBalancingScheme: "INTERNAL",
				AllowGlobalAccess:   tc.initial,
			}); err != nil {
				t.Fatal(err)
			}

			rule := &ForwardingRule{
				Name:                new(name),
				Lifecycle:           fi.LifecycleSync,
				IPProtocol:          "TCP",
				LoadBalancingScheme: new("INTERNAL"),
				AllowGlobalAccess:   tc.desired,
			}
			runTasks(t, t.Context(), cloud, map[string]fi.CloudupTask{"ForwardingRule/" + name: rule})

			got, err := client.Get(t.Context(), cloud.Project(), cloud.Region(), name)
			if err != nil {
				t.Fatal(err)
			}
			if got.Id != id || got.AllowGlobalAccess != tc.want {
				t.Errorf("forwarding rule ID = %d, global access = %t; want ID %d, global access = %t", got.Id, got.AllowGlobalAccess, id, tc.want)
			}
		})
	}
}
