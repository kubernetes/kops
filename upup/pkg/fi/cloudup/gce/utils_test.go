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

package gce

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/kops/pkg/apis/kops"
)

func TestSSHUsernameForImage(t *testing.T) {
	testcases := []struct {
		image    string
		expected string
	}{
		{
			image:    "ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20260615",
			expected: "ubuntu",
		},
		{
			image:    "ubuntu-2404-noble-amd64-v20260615",
			expected: "ubuntu",
		},
		{
			image:    "https://www.googleapis.com/compute/v1/projects/ubuntu-os-cloud/global/images/ubuntu-2404-noble-amd64-v20260615",
			expected: "ubuntu",
		},
		{
			image:    "cos-cloud/cos-stable-77-12371-114-0",
			expected: "admin",
		},
		{
			image:    "debian-cloud/debian-12-bookworm-v20260615",
			expected: "admin",
		},
		{
			image:    "my-project/my-custom-image",
			expected: "admin",
		},
	}

	for _, g := range testcases {
		t.Run(g.image, func(t *testing.T) {
			assert.Equal(t, g.expected, SSHUsernameForImage(g.image))
		})
	}
}

// TestUseStartupScript verifies when GCE instances use the "startup-script" metadata key vs
// "user-data". GCE only guarantees "startup-script" (Google Guest Agent) across Linux images,
// whereas additionalUserData requires "user-data" (cloud-init MIME multipart). When
// UseStartupScript is nil, kOps defaults to "startup-script" unless additionalUserData is set;
// an explicit true/false override always wins.
func TestUseStartupScript(t *testing.T) {
	additionalUserData := []kops.UserData{
		{
			Name:    "custom.sh",
			Type:    "text/x-shellscript",
			Content: "#!/bin/bash\necho hello\n",
		},
	}

	testcases := []struct {
		name string
		gce  *kops.GCESpec
		ig   *kops.InstanceGroup
		want bool
	}{
		{
			name: "nil gce and ig defaults to startup-script",
			want: true,
		},
		{
			name: "nil useStartupScript without additionalUserData defaults to startup-script",
			gce:  &kops.GCESpec{},
			ig:   &kops.InstanceGroup{},
			want: true,
		},
		{
			name: "nil useStartupScript with additionalUserData defaults to user-data",
			gce:  &kops.GCESpec{},
			ig:   &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{AdditionalUserData: additionalUserData}},
			want: false,
		},
		{
			name: "explicit true without additionalUserData uses startup-script",
			gce:  &kops.GCESpec{UseStartupScript: new(true)},
			ig:   &kops.InstanceGroup{},
			want: true,
		},
		{
			name: "explicit true with additionalUserData still returns true",
			gce:  &kops.GCESpec{UseStartupScript: new(true)},
			ig:   &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{AdditionalUserData: additionalUserData}},
			want: true,
		},
		{
			name: "explicit false without additionalUserData forces user-data",
			gce:  &kops.GCESpec{UseStartupScript: new(false)},
			ig:   &kops.InstanceGroup{},
			want: false,
		},
		{
			name: "explicit false with additionalUserData uses user-data",
			gce:  &kops.GCESpec{UseStartupScript: new(false)},
			ig:   &kops.InstanceGroup{Spec: kops.InstanceGroupSpec{AdditionalUserData: additionalUserData}},
			want: false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, UseStartupScript(tc.gce, tc.ig))
		})
	}
}
