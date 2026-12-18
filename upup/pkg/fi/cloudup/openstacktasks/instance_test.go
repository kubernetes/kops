/*
Copyright 2022 The Kubernetes Authors.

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

package openstacktasks

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"k8s.io/kops/pkg/truncate"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack"
)

func TestFilterPortsReturnsAllPorts(t *testing.T) {
	clusterName := "fakeCluster"

	allPorts := []ports.Port{
		{
			ID: "fakeID_1",
		},
		{
			ID: "fakeID_2",
		},
	}

	actualPorts := filterInstancePorts(allPorts, clusterName)

	if !reflect.DeepEqual(allPorts, actualPorts) {
		t.Fatalf("expected '%+v', but got '%+v", allPorts, actualPorts)
	}
}

func TestFilterPortsReturnsOnlyTaggedPort(t *testing.T) {
	clusterName := "fakeCluster"
	clusterNameTag := fmt.Sprintf("%s=%s", openstack.TagClusterName, clusterName)

	allPorts := []ports.Port{
		{
			ID: "fakeID_1",
		},
		{
			ID: "fakeID_2",
			Tags: []string{
				clusterNameTag,
			},
		},
	}

	expectedPorts := []ports.Port{
		allPorts[1],
	}
	actualPorts := filterInstancePorts(allPorts, clusterName)

	if !reflect.DeepEqual(expectedPorts, actualPorts) {
		t.Fatalf("expected '%+v', but got '%+v", expectedPorts, actualPorts)
	}
}

func TestFilterPortsReturnsOnlyTaggedPorts(t *testing.T) {
	clusterName := "fakeCluster"
	clusterNameTag := fmt.Sprintf("%s=%s", openstack.TagClusterName, clusterName)

	allPorts := []ports.Port{
		{
			ID: "fakeID_1",
			Tags: []string{
				clusterNameTag,
			},
		},
		{
			ID: "fakeID_2",
		},
		{
			ID: "fakeID_3",
			Tags: []string{
				clusterNameTag,
			},
		},
	}

	expectedPorts := []ports.Port{
		allPorts[0],
		allPorts[2],
	}
	actualPorts := filterInstancePorts(allPorts, clusterName)

	if !reflect.DeepEqual(expectedPorts, actualPorts) {
		t.Fatalf("expected '%+v', but got '%+v", expectedPorts, actualPorts)
	}
}

func TestFilterPortsReturnsOnlyTaggedPortsWithLongClustername(t *testing.T) {
	clusterName := "tom-software-dev-playground-real33-k8s-local"
	clusterNameTag := truncate.TruncateString(fmt.Sprintf("%s=%s", openstack.TagClusterName, clusterName), TRUNCATE_OPT)

	allPorts := []ports.Port{
		{
			ID: "fakeID_1",
			Tags: []string{
				clusterNameTag,
			},
		},
		{
			ID: "fakeID_2",
		},
		{
			ID: "fakeID_3",
			Tags: []string{
				clusterNameTag,
			},
		},
	}

	expectedPorts := []ports.Port{
		allPorts[0],
		allPorts[2],
	}
	actualPorts := filterInstancePorts(allPorts, clusterName)

	if !reflect.DeepEqual(expectedPorts, actualPorts) {
		t.Fatalf("expected '%+v', but got '%+v", expectedPorts, actualPorts)
	}
}

type bootVolumeTestCloud struct {
	openstack.OpenstackCloud
}

func (c bootVolumeTestCloud) GetImage(name string) (*images.Image, error) {
	return &images.Image{ID: "image-id", MinDiskGigabytes: 10}, nil
}

func TestIncludeBootVolumeOptions(t *testing.T) {
	target := openstack.NewOpenstackAPITarget(bootVolumeTestCloud{})
	tests := []struct {
		name             string
		metadata         map[string]string
		wantSize         int
		wantType         string
		wantMicroversion string
		wantErr          bool
	}{
		{
			name:     "boot from image",
			metadata: map[string]string{},
		},
		{
			name: "image minimum disk",
			metadata: map[string]string{
				openstack.BOOT_FROM_VOLUME: "true",
			},
			wantSize: 10,
		},
		{
			name: "explicit size without type",
			metadata: map[string]string{
				openstack.BOOT_FROM_VOLUME: "true",
				openstack.BOOT_VOLUME_SIZE: "25",
			},
			wantSize: 25,
		},
		{
			name: "explicit type",
			metadata: map[string]string{
				openstack.BOOT_FROM_VOLUME: "true",
				openstack.BOOT_VOLUME_SIZE: "25",
				openstack.BOOT_VOLUME_TYPE: "fast-1000",
			},
			wantSize:         25,
			wantType:         "fast-1000",
			wantMicroversion: openstack.ServerCreateVolumeTypeMicroversion,
		},
		{
			name: "empty type ignored",
			metadata: map[string]string{
				openstack.BOOT_FROM_VOLUME: "true",
				openstack.BOOT_VOLUME_TYPE: "",
			},
			wantSize: 10,
		},
		{
			name: "invalid size",
			metadata: map[string]string{
				openstack.BOOT_FROM_VOLUME: "true",
				openstack.BOOT_VOLUME_SIZE: "not-a-number",
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			instance := &Instance{
				Image:    new("image"),
				Metadata: tc.metadata,
			}
			got, microversion, err := includeBootVolumeOptions(target, instance, servers.CreateOpts{Name: "node"})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if microversion != tc.wantMicroversion {
				t.Fatalf("expected microversion %q, got %q", tc.wantMicroversion, microversion)
			}
			if tc.wantSize == 0 {
				if len(got.BlockDevice) != 0 {
					t.Fatalf("expected no block device, got %+v", got.BlockDevice)
				}
				return
			}
			if len(got.BlockDevice) != 1 {
				t.Fatalf("expected one block device, got %+v", got.BlockDevice)
			}
			bd := got.BlockDevice[0]
			if bd.VolumeSize != tc.wantSize || bd.VolumeType != tc.wantType {
				t.Fatalf("expected size %d type %q, got size %d type %q", tc.wantSize, tc.wantType, bd.VolumeSize, bd.VolumeType)
			}
		})
	}
}
