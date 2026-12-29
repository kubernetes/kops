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

package server

import (
	"fmt"
	"sort"
)

// RegionalEndpoint describes a kops-controller or kube-apiserver bootstrap
// endpoint deployed in a specific cloud region.
type RegionalEndpoint struct {
	Region   string
	Address  string
	Priority int
	Healthy  bool
}

// ResolveBootstrapEndpoint selects the best control-plane/kops-controller
// bootstrap endpoint for a node in localRegion:
//  1. Healthy endpoint in localRegion (lowest Priority, then lexicographical Address)
//  2. Healthy endpoint in any other region (lowest Priority, then Region/Address)
//  3. Error if no healthy endpoint is available.
func ResolveBootstrapEndpoint(localRegion string, endpoints []RegionalEndpoint) (RegionalEndpoint, error) {
	var local, remote []RegionalEndpoint
	for _, ep := range endpoints {
		if !ep.Healthy || ep.Address == "" {
			continue
		}
		if ep.Region == localRegion {
			local = append(local, ep)
		} else {
			remote = append(remote, ep)
		}
	}
	sortEndpoints := func(list []RegionalEndpoint) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].Priority != list[j].Priority {
				return list[i].Priority < list[j].Priority
			}
			if list[i].Region != list[j].Region {
				return list[i].Region < list[j].Region
			}
			return list[i].Address < list[j].Address
		})
	}
	if len(local) > 0 {
		sortEndpoints(local)
		return local[0], nil
	}
	if len(remote) > 0 {
		sortEndpoints(remote)
		return remote[0], nil
	}
	return RegionalEndpoint{}, fmt.Errorf("no healthy bootstrap endpoints available for region %q", localRegion)
}
