/*
Copyright 2019 The Kubernetes Authors.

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

package gcemodel

import (
	"fmt"
	"maps"
	"slices"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
	"k8s.io/kops/upup/pkg/fi/cloudup/gcetasks"
)

// NetworkModelBuilder configures network objects
type NetworkModelBuilder struct {
	*GCEModelContext
	Lifecycle fi.Lifecycle
}

var _ fi.CloudupModelBuilder = &NetworkModelBuilder{}

func (b *NetworkModelBuilder) Build(c *fi.CloudupModelBuilderContext) error {
	sharedNetwork := b.Cluster.Spec.Networking.NetworkID != ""

	network, err := b.LinkToNetwork()
	if err != nil {
		return nil
	}
	network.Lifecycle = b.Lifecycle
	network.Shared = new(sharedNetwork)
	if !sharedNetwork {
		// As we're creating the network, we're also creating the subnets.
		// We therefore use custom mode, for a few reasons:
		// 1) We aren't going to use the auto-allocated subnets anyway
		// 2) The GCE docs recommend that production usage plan CIDR allocation by using custom mode
		network.Mode = "custom"
	}
	c.AddTask(network)

	for i := range b.Cluster.Spec.Networking.Subnets {
		subnet := &b.Cluster.Spec.Networking.Subnets[i]

		sharedSubnet := subnet.ID != ""

		network, err := b.LinkToNetwork()
		if err != nil {
			return nil
		}
		region := subnet.Region
		if region == "" {
			region = b.Region
		}
		t := &gcetasks.Subnet{
			Name:              b.LinkToSubnet(subnet).Name,
			Network:           network,
			Lifecycle:         b.Lifecycle,
			Region:            new(region),
			Shared:            new(sharedSubnet),
			SecondaryIpRanges: make(map[string]string),
		}

		if subnet.CIDR != "" {
			t.CIDR = new(subnet.CIDR)
		}

		stackType := "IPV4_ONLY"
		if b.IsIPv6Only() {
			// The subnets are dual-mode; IPV6_ONLY is not yet supported.
			// This means that VMs will get an IPv4 and a /96 IPv6.
			// However, pods will still be IPv6 only.
			stackType = "IPV4_IPV6"

			// Ipv6AccessType must be set when enabling IPv6.
			// EXTERNAL is currently the only supported value
			ipv6AccessType := "EXTERNAL"
			t.Ipv6AccessType = &ipv6AccessType
		}
		t.StackType = &stackType

		t.SecondaryIpRanges = make(map[string]string)
		if gce.UsesIPAliases(b.Cluster) {
			// The primary CIDR is used by the nodes,
			// services and pods draw from the secondary IP ranges.
			// All the CIDRs must be valid RFC1918 IP addresses, which makes conversion from the "pure kubenet" 100.64.0.0 GCE range difficult

			t.CIDR = new(subnet.CIDR)
			t.SecondaryIpRanges[b.NameForIPAliasRange("pods")] = b.Cluster.Spec.Networking.PodCIDR
			t.SecondaryIpRanges[b.NameForIPAliasRange("services")] = b.Cluster.Spec.Networking.ServiceClusterIPRange
		}

		c.AddTask(t)
	}

	// Create a CloudNAT for private topology.
	{
		// We only consider private subnets.
		// Then if we are creating subnet, we will create a NAT gateway tied to those subnets.
		// This can be over-ridden by specifying "external", in which case we will not create a NAT gateway.
		// If we are reusing an existing subnet, we assume that the NAT gateway is already configured.

		subnetworksByRegion := make(map[string][]*gcetasks.Subnet)

		for i := range b.Cluster.Spec.Networking.Subnets {
			subnet := &b.Cluster.Spec.Networking.Subnets[i]
			// Only need to deal with private subnets
			if subnet.Type != kops.SubnetTypeDualStack && subnet.Type != kops.SubnetTypePrivate {
				continue
			}

			// If we're in an existing subnet, we assume egress is already configured.
			if subnet.ID != "" {
				continue
			}

			switch subnet.Egress {
			case kops.EgressExternal:
				// User has request we ignore this
				continue

			case kops.EgressNatGateway, "":
				// OK, should create
				region := subnet.Region
				if region == "" {
					region = b.Region
				}
				subnetworksByRegion[region] = append(subnetworksByRegion[region], b.LinkToSubnet(subnet))

			default:
				return fmt.Errorf("egress mode %q is not supported", subnet.Egress)
			}
		}

		if len(subnetworksByRegion) != 0 {
			network, err := b.LinkToNetwork()
			if err != nil {
				return nil
			}
			regions := slices.Sorted(maps.Keys(subnetworksByRegion))
			for _, region := range regions {
				routerName := b.NameForRouter("nat")
				if region != b.Region {
					routerName = b.NameForRouter("nat-" + region)
				}
				r := &gcetasks.Router{
					Name:                          new(routerName),
					Lifecycle:                     b.Lifecycle,
					Network:                       network,
					Region:                        new(region),
					NATIPAllocationOption:         new(gcetasks.NATIPAllocationOptionAutoOnly),
					SourceSubnetworkIPRangesToNAT: new(gcetasks.SourceSubnetworkIPRangesSpecificSubnets),
					Subnetworks:                   subnetworksByRegion[region],
				}
				c.AddTask(r)
			}
		}
	}

	return nil
}
