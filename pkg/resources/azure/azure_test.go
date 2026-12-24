/*
Copyright 2020 The Kubernetes Authors.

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

package azure

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	authz "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/authorization/armauthorization/v3"
	compute "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"
	network "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v7"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v3"
	"k8s.io/kops/pkg/resources"
	"k8s.io/kops/upup/pkg/fi/cloudup/azure"
	"k8s.io/kops/upup/pkg/fi/cloudup/azuretasks"
)

type failingNICCloud struct {
	azure.AzureCloud
	calls int
	err   error
}

func (c *failingNICCloud) NetworkInterface() azure.NetworkInterfacesClient {
	return c
}

func (c *failingNICCloud) ListScaleSetsNetworkInterfaces(context.Context, string, string) ([]*network.Interface, error) {
	c.calls++
	return nil, c.err
}

func TestBuildDumpRetainsAzureVMsOnNICListFailure(t *testing.T) {
	const vmssID = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss"
	cloud := &failingNICCloud{
		AzureCloud: azuretasks.NewMockAzureCloud("eastus"),
		err:        errors.New("NIC listing denied"),
	}

	inventory := make(map[string]*resources.Resource)
	for i, user := range []string{"alice", "bob"} {
		name := fmt.Sprintf("vm-%d", i)
		inventory[name] = &resources.Resource{
			ID:     fmt.Sprintf("%s/virtualMachines/%d", vmssID, i),
			Type:   typeVMScaleSetVM,
			Dumper: DumpVMScaleSetVM,
			Obj: &compute.VirtualMachineScaleSetVM{
				Properties: &compute.VirtualMachineScaleSetVMProperties{
					OSProfile: &compute.OSProfile{ComputerName: to.Ptr(name), AdminUsername: to.Ptr(user)},
				},
				Tags: map[string]*string{azure.TagNameRolePrefix + azure.TagRoleControlPlane: to.Ptr("1")},
			},
		}
	}

	dump, err := resources.BuildDump(t.Context(), cloud, inventory)
	if !errors.Is(err, cloud.err) || strings.Count(err.Error(), cloud.err.Error()) != 1 {
		t.Errorf("expected one NIC listing error, got %v", err)
	}
	if cloud.calls != 1 {
		t.Errorf("NIC list calls = %d, want 1", cloud.calls)
	}
	want := []*resources.Instance{
		{Name: "vm-0", SSHUser: "alice", Roles: []string{"control-plane"}},
		{Name: "vm-1", SSHUser: "bob", Roles: []string{"control-plane"}},
	}
	if !reflect.DeepEqual(dump.Instances, want) {
		t.Errorf("instances = %+v, want %+v", dump.Instances, want)
	}
}

func TestListResourcesAzure(t *testing.T) {
	const (
		clusterName    = "cluster"
		irrelevantName = "irrelevant"
		principalID    = "pid"
		subscriptionID = "00000000-0000-0000-0000-000000000000"
		rgID           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg"
		vnetID         = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet"
		subnetID       = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/virtualNetworks/vnet/subnets/subnet"
		rtID           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/routeTables/rt"
		vmssID         = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss"
		vmID           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss/virtualmachines/0"
		diskID         = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Compute/disks/disk"
		raID           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Authorization/roleAssignments/ra"
		lbID           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Network/loadBalancers/lb"
	)

	rg, _ := arm.ParseResourceID(rgID)
	rgName := rg.Name
	vnet, _ := arm.ParseResourceID(vnetID)
	vnetName := vnet.Name
	vmss, _ := arm.ParseResourceID(vmssID)
	vmssName := vmss.Name
	vm, _ := arm.ParseResourceID(vmID)
	vmName := vm.Name
	disk, _ := arm.ParseResourceID(diskID)
	diskName := disk.Name
	subnet, _ := arm.ParseResourceID(subnetID)
	subnetName := subnet.Name
	rt, _ := arm.ParseResourceID(rtID)
	rtName := rt.Name
	ra, _ := arm.ParseResourceID(raID)
	raName := ra.Name
	lb, _ := arm.ParseResourceID(lbID)
	lbName := lb.Name

	clusterTags := map[string]*string{
		azure.TagClusterName: to.Ptr(clusterName),
	}

	cloud := azuretasks.NewMockAzureCloud("eastus")
	// Set up resources in the mock clients.
	rgs := cloud.ResourceGroupsClient.RGs
	rgs[rgName] = &armresources.ResourceGroup{
		ID:   to.Ptr(rgID),
		Name: to.Ptr(rgName),
		Tags: clusterTags,
	}
	rgs[irrelevantName] = &armresources.ResourceGroup{
		Name: to.Ptr(irrelevantName),
	}

	vnets := cloud.VirtualNetworksClient.VNets
	vnets[vnetName] = &network.VirtualNetwork{
		ID:         to.Ptr(vnetID),
		Name:       to.Ptr(vnetName),
		Tags:       clusterTags,
		Properties: &network.VirtualNetworkPropertiesFormat{},
	}
	vnets[irrelevantName] = &network.VirtualNetwork{
		Name: to.Ptr(irrelevantName),
	}

	subnets := cloud.SubnetsClient.Subnets
	subnets[rgName] = &network.Subnet{
		ID:         to.Ptr(subnetID),
		Name:       to.Ptr(subnetName),
		Properties: &network.SubnetPropertiesFormat{},
	}
	vnets[irrelevantName] = &network.VirtualNetwork{
		Name: to.Ptr(irrelevantName),
	}

	rts := cloud.RouteTablesClient.RTs
	rts[rtName] = &network.RouteTable{
		ID:   to.Ptr(rtID),
		Name: to.Ptr(rtName),
		Tags: clusterTags,
	}
	rts[irrelevantName] = &network.RouteTable{
		Name: to.Ptr(irrelevantName),
	}

	vmsses := cloud.VMScaleSetsClient.VMSSes
	networkConfig := &compute.VirtualMachineScaleSetNetworkConfiguration{
		Properties: &compute.VirtualMachineScaleSetNetworkConfigurationProperties{
			IPConfigurations: []*compute.VirtualMachineScaleSetIPConfiguration{
				{
					Properties: &compute.VirtualMachineScaleSetIPConfigurationProperties{
						Subnet: &compute.APIEntityReference{
							ID: to.Ptr(subnetID),
						},
					},
				},
			},
		},
	}
	vmsses[vmssName] = &compute.VirtualMachineScaleSet{
		ID:   to.Ptr(vmssID),
		Name: to.Ptr(vmssName),
		Tags: clusterTags,
		Properties: &compute.VirtualMachineScaleSetProperties{
			VirtualMachineProfile: &compute.VirtualMachineScaleSetVMProfile{
				NetworkProfile: &compute.VirtualMachineScaleSetNetworkProfile{
					NetworkInterfaceConfigurations: []*compute.VirtualMachineScaleSetNetworkConfiguration{
						networkConfig,
					},
				},
			},
		},
		Identity: &compute.VirtualMachineScaleSetIdentity{
			Type:        to.Ptr(compute.ResourceIdentityTypeSystemAssigned),
			PrincipalID: to.Ptr(principalID),
		},
	}
	vmsses[irrelevantName] = &compute.VirtualMachineScaleSet{
		Name: to.Ptr(irrelevantName),
	}

	vms := cloud.VMScaleSetVMsClient.VMs
	vms[vmName] = &compute.VirtualMachineScaleSetVM{
		ID:   to.Ptr(vmID),
		Name: to.Ptr(vmName),
		Properties: &compute.VirtualMachineScaleSetVMProperties{
			StorageProfile: &compute.StorageProfile{
				DataDisks: []*compute.DataDisk{
					{
						Name: to.Ptr(diskName),
					},
				},
			},
		},
	}

	disks := cloud.DisksClient.Disks
	disks[diskName] = &compute.Disk{
		ID:        to.Ptr(diskID),
		Name:      to.Ptr(diskName),
		ManagedBy: to.Ptr(vmID),
		Tags:      clusterTags,
	}
	disks[irrelevantName] = &compute.Disk{
		Name: to.Ptr(irrelevantName),
	}

	ras := cloud.RoleAssignmentsClient.RAs
	ras[raName] = &authz.RoleAssignment{
		ID:   to.Ptr(raID),
		Name: to.Ptr(raName),
		Properties: &authz.RoleAssignmentProperties{
			Scope:       to.Ptr("scope"),
			PrincipalID: to.Ptr(principalID),
		},
	}
	disks[irrelevantName] = &compute.Disk{
		Name: to.Ptr(irrelevantName),
	}

	lbs := cloud.LoadBalancersClient.LBs
	lbs[lbName] = &network.LoadBalancer{
		ID:         to.Ptr(lbID),
		Name:       to.Ptr(lbName),
		Tags:       clusterTags,
		Properties: &network.LoadBalancerPropertiesFormat{},
	}
	lbs[irrelevantName] = &network.LoadBalancer{
		Name: to.Ptr(irrelevantName),
	}

	// Call listResourcesAzure.
	g := resourceGetter{
		cloud: cloud,
		clusterInfo: resources.ClusterInfo{
			Name:                     clusterName,
			AzureSubscriptionID:      subscriptionID,
			AzureResourceGroupName:   rgName,
			AzureResourceGroupShared: true,
		},
	}
	actual, err := g.listResourcesAzure()
	if err != nil {
		t.Fatalf("unexpected error %s", err)
	}

	// Convert the resource map to its digest and compare with the expected.
	type resourceDigest struct {
		rtype   string
		name    string
		blocks  []string
		blocked []string
		shared  bool
	}
	toDigests := func(rs map[string]*resources.Resource) map[string]*resourceDigest {
		d := map[string]*resourceDigest{}
		for k, r := range rs {
			blocks := slices.Clone(r.Blocks)
			blocked := slices.Clone(r.Blocked)
			slices.Sort(blocks)
			slices.Sort(blocked)
			d[k] = &resourceDigest{
				rtype:   r.Type,
				name:    r.Name,
				blocks:  blocks,
				blocked: blocked,
				shared:  r.Shared,
			}
		}
		return d
	}
	a := toDigests(actual)
	e := map[string]*resourceDigest{
		toKey(typeResourceGroup, rgID): {
			rtype:  typeResourceGroup,
			name:   rgName,
			shared: true,
		},
		toKey(typeVirtualNetwork, vnetID): {
			rtype:  typeVirtualNetwork,
			name:   vnetName,
			blocks: []string{toKey(typeResourceGroup, rgID)},
		},
		toKey(typeSubnet, subnetID): {
			rtype: typeSubnet,
			name:  subnetName,
			blocks: []string{
				toKey(typeResourceGroup, rgID),
				toKey(typeVirtualNetwork, vnetID),
			},
		},
		toKey(typeRouteTable, rtID): {
			rtype:  typeRouteTable,
			name:   rtName,
			blocks: []string{toKey(typeResourceGroup, rgID)},
		},
		toKey(typeVMScaleSet, vmssID): {
			rtype: typeVMScaleSet,
			name:  vmssName,
			blocks: []string{
				toKey(typeResourceGroup, rgID),
				toKey(typeSubnet, subnetID),
				toKey(typeVirtualNetwork, vnetID),
			},
			blocked: []string{
				toKey(typeVMScaleSetVM, vmID),
			},
		},
		toKey(typeDisk, diskID): {
			rtype:   typeDisk,
			name:    diskName,
			blocks:  []string{toKey(typeResourceGroup, rgID)},
			blocked: []string{toKey(typeVMScaleSet, vmssID)},
		},
		toKey(typeRoleAssignment, raID): {
			rtype:   typeRoleAssignment,
			name:    raName,
			blocks:  []string{toKey(typeResourceGroup, rgID)},
			blocked: []string{toKey(typeVMScaleSet, vmssID)},
		},
		toKey(typeLoadBalancer, lbID): {
			rtype:  typeLoadBalancer,
			name:   lbName,
			blocks: []string{toKey(typeResourceGroup, rgID)},
		},
		toKey(typeVMScaleSetVM, vmID): {
			rtype:  typeVMScaleSetVM,
			name:   vmName,
			blocks: []string{toKey(typeResourceGroup, rgID), toKey(typeVMScaleSet, vmssID)},
		},
	}
	if !reflect.DeepEqual(a, e) {
		t.Errorf("expected %+v, but got %+v", e, a)
	}
}

func TestToDiskResource_ManagedBy(t *testing.T) {
	g := resourceGetter{
		clusterInfo: resources.ClusterInfo{
			AzureSubscriptionID:    "sub",
			AzureResourceGroupName: "rg",
		},
	}

	diskID := "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/disks/disk"
	diskName := "disk"
	vmssID := "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Compute/virtualMachineScaleSets/vmss"

	tests := []struct {
		name        string
		managedBy   *string
		wantBlocked []string
	}{
		{
			name:      "nil ManagedBy",
			managedBy: nil,
		},
		{
			name:        "valid ManagedBy blocks on parent VMSS",
			managedBy:   to.Ptr(vmssID + "/virtualMachines/0"),
			wantBlocked: []string{toKey(typeVMScaleSet, vmssID)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			disk := &compute.Disk{
				ID:        to.Ptr(diskID),
				Name:      to.Ptr(diskName),
				ManagedBy: tc.managedBy,
			}
			r := g.toDiskResource(disk)
			if !reflect.DeepEqual(r.Blocked, tc.wantBlocked) {
				t.Errorf("got Blocked=%v, want %v", r.Blocked, tc.wantBlocked)
			}
		})
	}
}

func TestIsOwnedByCluster(t *testing.T) {
	clusterName := "test-cluster"

	testCases := []struct {
		tags     map[string]*string
		expected bool
	}{
		{
			tags: map[string]*string{
				azure.TagClusterName: to.Ptr(clusterName),
			},
			expected: true,
		},
		{
			tags: map[string]*string{
				azure.TagClusterName: to.Ptr(clusterName),
				"other-key":          to.Ptr("other-tag"),
			},
			expected: true,
		},
		{
			tags: map[string]*string{
				"other-key": to.Ptr("other-tag"),
			},
			expected: false,
		},
		{
			tags: map[string]*string{
				azure.TagClusterName: to.Ptr("different-cluster"),
			},
			expected: false,
		},
	}
	for i, tc := range testCases {
		t.Run(fmt.Sprintf("test case %d", i), func(t *testing.T) {
			g := &resourceGetter{
				clusterInfo: resources.ClusterInfo{
					Name: clusterName,
				},
			}
			a := g.isOwnedByCluster(tc.tags)
			if a != tc.expected {
				t.Errorf("expected %t, but got %t", tc.expected, a)
			}
		})
	}
}
