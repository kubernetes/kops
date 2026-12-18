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
	"testing"

	"time"

	"github.com/gophercloud/gophercloud/v2"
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
	tests := []struct {
		name             string
		microversion     string
		wantMicroversion string
	}{
		{name: "default", microversion: "", wantMicroversion: "2.47"},
		{name: "volume type", microversion: ServerCreateVolumeTypeMicroversion, wantMicroversion: "2.67"},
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
				Microversion:   "2.47",
			}
			cloud := createInstanceTestCloud{client: client}

			if _, err := createInstance(cloud, servers.CreateOpts{Name: "node"}, nil, "", tc.microversion); err != nil {
				t.Fatalf("createInstance failed: %v", err)
			}
			if gotMicroversion != tc.wantMicroversion {
				t.Fatalf("expected request microversion %q, got %q", tc.wantMicroversion, gotMicroversion)
			}
			if client.Microversion != "2.47" {
				t.Fatalf("shared compute client microversion changed to %q", client.Microversion)
			}
		})
	}
}
