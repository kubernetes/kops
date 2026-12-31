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
	"context"
	"maps"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	l3floatingip "github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/kops/cloudmock/openstack/mockblockstorage"
	"k8s.io/kops/cloudmock/openstack/mockcompute"
	"k8s.io/kops/cloudmock/openstack/mockdns"
	"k8s.io/kops/cloudmock/openstack/mockimage"
	"k8s.io/kops/cloudmock/openstack/mockloadbalancer"
	"k8s.io/kops/cloudmock/openstack/mocknetworking"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/cloudinstances"
)

// surgeMockCloud wires a MockCloud with its backing mocks, mirroring
// testutils.SetupMockOpenstack without the external network records.
func surgeMockCloud(t *testing.T) *MockCloud {
	t.Helper()
	c := InstallMockOpenstackCloud("us-test1")
	c.MockCinderClient = mockblockstorage.CreateClient()
	c.MockNeutronClient = mocknetworking.CreateClient()
	c.MockLBClient = mockloadbalancer.CreateClient()
	c.MockNovaClient = mockcompute.CreateClient(c.MockNeutronClient.ServiceClient())
	c.MockDNSClient = mockdns.CreateClient()
	c.MockImageClient = mockimage.CreateClient()
	return c
}

func createSurgeTestServer(t *testing.T, c *MockCloud, name string, metadata map[string]string) *servers.Server {
	t.Helper()
	port, err := c.CreatePort(ports.CreateOpts{
		Name:      "port-" + name,
		NetworkID: "test",
	})
	if err != nil {
		t.Fatalf("failed to create port: %v", err)
	}
	server, err := c.CreateInstance(servers.CreateOpts{
		Name:     name,
		Metadata: metadata,
		Networks: []servers.Network{{Port: port.ID}},
	}, nil, "")
	if err != nil {
		t.Fatalf("failed to create server: %v", err)
	}
	return server
}

func TestDetachSurgeSourceMarksServerAndRenamesPort(t *testing.T) {
	c := surgeMockCloud(t)
	server := createSurgeTestServer(t, c, "nodes-1", nil)

	if err := c.DetachInstance(&cloudinstances.CloudInstance{ID: server.ID}); err != nil {
		t.Fatalf("detach failed: %v", err)
	}

	got, err := c.GetInstance(server.ID)
	if err != nil {
		t.Fatalf("failed to get instance: %v", err)
	}
	assert.Equal(t, "true", got.Metadata[TagDetached], "server should carry the detached marker")

	attached, err := c.ListPorts(ports.ListOpts{DeviceID: server.ID})
	if err != nil {
		t.Fatalf("failed to list ports: %v", err)
	}
	if assert.Len(t, attached, 1, "server should still have one attached port") {
		assert.Equal(t, "port-nodes-1"+surgePortSuffix, attached[0].Name, "port should be renamed out of the slot's port-task name")
	}

	// Detaching again must be a no-op: no error, no double suffix.
	if err := c.DetachInstance(&cloudinstances.CloudInstance{ID: server.ID}); err != nil {
		t.Fatalf("second detach failed: %v", err)
	}
	attached, err = c.ListPorts(ports.ListOpts{DeviceID: server.ID})
	if err != nil {
		t.Fatalf("failed to list ports: %v", err)
	}
	assert.Equal(t, "port-nodes-1"+surgePortSuffix, attached[0].Name, "port must not be suffixed twice")
}

func TestOsBuildCloudInstanceGroupClassifiesDetachedInstance(t *testing.T) {
	c := surgeMockCloud(t)
	clusterName := "test.k8s.local"
	metadata := map[string]string{
		"k8s":                     clusterName,
		TagKopsInstanceGroup:      "nodes-1",
		TagKopsRole:               "node",
		TagKopsNetwork:            "test",
		INSTANCE_GROUP_GENERATION: "0",
		CLUSTER_GENERATION:        "0",
	}
	createSurgeTestServer(t, c, "nodes-1-up-to-date", metadata)
	detachedMetadata := maps.Clone(metadata)
	detachedMetadata[TagDetached] = "true"
	createSurgeTestServer(t, c, "nodes-1-detached", detachedMetadata)

	cluster := &kops.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName}}
	ig := &kops.InstanceGroup{ObjectMeta: metav1.ObjectMeta{Name: "nodes-1"}}
	group, err := osBuildCloudInstanceGroup(c, cluster, ig, map[string]*v1.Node{})
	if err != nil {
		t.Fatalf("failed to build cloud instance group: %v", err)
	}

	assert.Len(t, group.Ready, 1, "the up-to-date instance should be ready")
	if assert.Len(t, group.NeedUpdate, 1, "the detached instance should need update") {
		assert.Equal(t, cloudinstances.CloudInstanceStatusDetached, group.NeedUpdate[0].Status, "detached instance must be reported as detached")
	}
}

func TestDeleteSurgeSourceCleansPortAndHandsOffFloatingIP(t *testing.T) {
	c := surgeMockCloud(t)
	server := createSurgeTestServer(t, c, "nodes-1", map[string]string{
		TagKopsName: "nodes-1",
	})
	if err := c.DetachInstance(&cloudinstances.CloudInstance{ID: server.ID}); err != nil {
		t.Fatalf("detach failed: %v", err)
	}

	// The slot's replacement port, as the apply would provision it.
	replacementPort, err := c.CreatePort(ports.CreateOpts{
		Name:      "port-nodes-1",
		NetworkID: "test",
	})
	if err != nil {
		t.Fatalf("failed to create replacement port: %v", err)
	}

	// A floating IP bound to the surge source's (renamed) port.
	fip, err := c.CreateL3FloatingIP(l3floatingip.CreateOpts{
		FloatingIP:        "10.0.0.99",
		FloatingNetworkID: "external",
	})
	if err != nil {
		t.Fatalf("failed to create floating ip: %v", err)
	}
	attached, err := c.ListPorts(ports.ListOpts{DeviceID: server.ID})
	if err != nil {
		t.Fatalf("failed to list ports: %v", err)
	}
	if _, err := l3floatingip.Update(context.TODO(), c.NetworkingClient(), fip.ID, l3floatingip.UpdateOpts{PortID: &attached[0].ID}).Extract(); err != nil {
		t.Fatalf("failed to bind floating ip: %v", err)
	}

	if err := c.DeleteInstanceWithID(server.ID); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	leftover, err := c.ListPorts(ports.ListOpts{DeviceID: server.ID})
	if err != nil {
		t.Fatalf("failed to list ports: %v", err)
	}
	assert.Empty(t, leftover, "the renamed surge port must be deleted with its instance")

	gotFip, err := c.GetL3FloatingIP(fip.ID)
	if err != nil {
		t.Fatalf("failed to get floating ip: %v", err)
	}
	assert.Equal(t, replacementPort.ID, gotFip.PortID, "floating ip should move to the replacement port")
}

func TestDeleteNonSurgeInstanceKeepsPort(t *testing.T) {
	c := surgeMockCloud(t)
	server := createSurgeTestServer(t, c, "nodes-1", nil)

	if err := c.DeleteInstanceWithID(server.ID); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	// A non-surge deletion must not touch the instance's port: the slot's
	// port-task still matches it and the next apply reuses it.
	leftover, err := c.ListPorts(ports.ListOpts{DeviceID: server.ID})
	if err != nil {
		t.Fatalf("failed to list ports: %v", err)
	}
	if assert.Len(t, leftover, 1) {
		assert.Equal(t, "port-nodes-1", leftover[0].Name, "port must keep its slot name")
	}
}
