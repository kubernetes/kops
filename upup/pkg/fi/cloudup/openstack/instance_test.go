/*
Copyright 2023 The Kubernetes Authors.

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
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
)

type WaitForStatusActiveMock struct {
	server *servers.Server
	OpenstackCloud
}

func (c WaitForStatusActiveMock) GetInstance(id string) (*servers.Server, error) {
	if id == c.server.ID {
		return c.server, nil
	}

	return nil, fmt.Errorf("Server with ID '%s' not found.", id)
}

func createWaitForStatusActiveMock(serverID string, serverStatus string) *WaitForStatusActiveMock {
	return &WaitForStatusActiveMock{
		server: &servers.Server{
			ID:     serverID,
			Status: serverStatus,
		},
	}
}

func Test_WaitForStatusActiveIsSuccessful(t *testing.T) {
	serverID := "mock-id"
	c := createWaitForStatusActiveMock(serverID, activeStatus)

	err := waitForStatusActive(c, serverID, nil)

	assertTestResults(t, err, nil, nil)
}

func Test_WaitForStatusActiveResultsInInstanceNotFound(t *testing.T) {
	serverID := "mock-id"
	c := createWaitForStatusActiveMock(serverID, activeStatus)

	wrongServerID := "wrong-id"
	actualErr := waitForStatusActive(c, wrongServerID, nil)

	expectedErr := fmt.Errorf("Server with ID '%s' not found.", wrongServerID)
	assertTestResults(t, nil, expectedErr, actualErr)
}

func Test_WaitForStatusActiveResultsInUnableToCreateServer(t *testing.T) {
	serverID := "mock-id"
	c := createWaitForStatusActiveMock(serverID, errorStatus)

	actualErr := waitForStatusActive(c, serverID, nil)

	expectedErr := fmt.Errorf("unable to create server: {0 0001-01-01 00:00:00 +0000 UTC  }")
	assertTestResults(t, nil, expectedErr, actualErr)
}

func Test_WaitForStatusActiveResultsInTimeout(t *testing.T) {
	serverID := "mock-id"
	c := createWaitForStatusActiveMock(serverID, "BUILD")

	actualErr := waitForStatusActive(c, serverID, new(time.Second))

	expectedErr := context.DeadlineExceeded
	assertTestResults(t, nil, expectedErr, actualErr)
}

func assertTestResults(t *testing.T, err error, expected interface{}, actual interface{}) {
	if err != nil {
		t.Fatalf("unexpected error: %s", err)
	}

	if !reflect.DeepEqual(expected, actual) {
		t.Fatalf("expected %+v, but got %+v", expected, actual)
	}
}

type createInstanceTestCloud struct {
	OpenstackCloud
	client *gophercloud.ServiceClient
}

func (c createInstanceTestCloud) ComputeClient() *gophercloud.ServiceClient {
	return c.client
}

func (c createInstanceTestCloud) GetInstance(id string) (*servers.Server, error) {
	return &servers.Server{ID: id, Status: activeStatus}, nil
}

func TestCreateInstanceScopesMicroversion(t *testing.T) {
	typedRoot := []servers.BlockDevice{{
		BootIndex:       0,
		DestinationType: "volume",
		SourceType:      "image",
		UUID:            "image-id",
		VolumeSize:      20,
		VolumeType:      "ssd",
	}}
	untypedRoot := []servers.BlockDevice{{
		BootIndex:       0,
		DestinationType: "volume",
		SourceType:      "image",
		UUID:            "image-id",
		VolumeSize:      20,
	}}

	tests := []struct {
		name               string
		clientMicroversion string
		opts               servers.CreateOptsBuilder
		wantMicroversion   string
	}{
		{
			name:               "no block device",
			clientMicroversion: "2.47",
			opts:               servers.CreateOpts{Name: "node"},
			wantMicroversion:   "2.47",
		},
		{
			name:               "block device without volume type",
			clientMicroversion: "2.47",
			opts:               servers.CreateOpts{Name: "node", BlockDevice: untypedRoot},
			wantMicroversion:   "2.47",
		},
		{
			name:               "block device with volume type",
			clientMicroversion: "2.47",
			opts:               servers.CreateOpts{Name: "node", BlockDevice: typedRoot},
			wantMicroversion:   "2.67",
		},
		{
			name:               "volume type inside key pair options",
			clientMicroversion: "2.47",
			opts: keypairs.CreateOptsExt{
				CreateOptsBuilder: servers.CreateOpts{Name: "node", BlockDevice: typedRoot},
				KeyName:           "key",
			},
			wantMicroversion: "2.67",
		},
		{
			name:               "client already above 2.67",
			clientMicroversion: "2.90",
			opts:               servers.CreateOpts{Name: "node", BlockDevice: typedRoot},
			wantMicroversion:   "2.90",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotMicroversion string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMicroversion = r.Header.Get("X-OpenStack-Nova-API-Version")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprint(w, `{"server":{"id":"server-id","status":"ACTIVE"}}`)
			}))
			defer server.Close()

			client := &gophercloud.ServiceClient{
				ProviderClient: &gophercloud.ProviderClient{},
				Endpoint:       server.URL + "/",
				Type:           "compute",
				Microversion:   tc.clientMicroversion,
			}
			cloud := createInstanceTestCloud{client: client}

			if _, err := createInstance(cloud, tc.opts, nil, ""); err != nil {
				t.Fatalf("createInstance failed: %v", err)
			}
			if gotMicroversion != tc.wantMicroversion {
				t.Fatalf("expected request microversion %q, got %q", tc.wantMicroversion, gotMicroversion)
			}
			if client.Microversion != tc.clientMicroversion {
				t.Fatalf("shared compute client microversion changed from %q to %q", tc.clientMicroversion, client.Microversion)
			}
		})
	}
}

func TestMicroversionAtLeast(t *testing.T) {
	tests := []struct {
		have, want string
		expected   bool
	}{
		{have: "2.47", want: "2.67", expected: false},
		{have: "2.67", want: "2.67", expected: true},
		{have: "2.100", want: "2.67", expected: true},
		{have: "3.0", want: "2.67", expected: true},
		{have: "latest", want: "2.67", expected: true},
		{have: "", want: "2.67", expected: false},
		{have: "two", want: "2.67", expected: false},
	}
	for _, tc := range tests {
		if got := microversionAtLeast(tc.have, tc.want); got != tc.expected {
			t.Errorf("microversionAtLeast(%q, %q) = %v, expected %v", tc.have, tc.want, got, tc.expected)
		}
	}
}
