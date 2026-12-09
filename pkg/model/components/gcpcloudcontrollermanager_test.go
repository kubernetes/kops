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

package components

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/kops/util"
)

func TestGCPCloudControllerManagerCloudRoutes(t *testing.T) {
	tests := []struct {
		name                string
		networking          kops.NetworkingSpec
		wantConfigureRoutes *bool
		wantControllers     []string
	}{
		{
			name: "cilium default vxlan overlay disables cloud routes",
			networking: kops.NetworkingSpec{
				Cilium: &kops.CiliumNetworkingSpec{},
			},
			wantConfigureRoutes: new(false),
			wantControllers:     []string{"*"},
		},
		{
			name: "cilium geneve overlay disables cloud routes",
			networking: kops.NetworkingSpec{
				Cilium: &kops.CiliumNetworkingSpec{Tunnel: "geneve"},
			},
			wantConfigureRoutes: new(false),
			wantControllers:     []string{"*"},
		},
		{
			name: "cilium tunnel disabled enables cloud routes",
			networking: kops.NetworkingSpec{
				Cilium: &kops.CiliumNetworkingSpec{Tunnel: "disabled"},
			},
			wantConfigureRoutes: new(true),
			wantControllers:     []string{"*"},
		},
		{
			name: "calico disables cloud routes",
			networking: kops.NetworkingSpec{
				Calico: &kops.CalicoNetworkingSpec{},
			},
			wantConfigureRoutes: new(false),
			wantControllers:     []string{"*"},
		},
		{
			name: "flannel disables cloud routes",
			networking: kops.NetworkingSpec{
				Flannel: &kops.FlannelNetworkingSpec{},
			},
			wantConfigureRoutes: new(false),
			wantControllers:     []string{"*"},
		},
		{
			name: "gcp ipalias disables cloud routes",
			networking: kops.NetworkingSpec{
				GCP: &kops.GCPNetworkingSpec{},
			},
			wantConfigureRoutes: new(false),
			wantControllers:     []string{"*"},
		},
		{
			name: "kubenet enables cloud routes",
			networking: kops.NetworkingSpec{
				Kubenet: &kops.KubenetNetworkingSpec{},
			},
			wantConfigureRoutes: new(true),
			wantControllers:     []string{"*"},
		},
	}

	k8sVersion, err := util.ParseKubernetesVersion("1.35.0")
	require.NoError(t, err)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						GCE: &kops.GCESpec{},
					},
					Networking: tc.networking,
				},
			}
			b := &GCPCloudControllerManagerOptionsBuilder{
				OptionsContext: &OptionsContext{
					ClusterName:       "test.example.com",
					KubernetesVersion: *k8sVersion,
				},
			}
			require.NoError(t, b.BuildOptions(cluster))
			ccm := cluster.Spec.ExternalCloudControllerManager
			require.NotNil(t, ccm)
			assert.Equal(t, tc.wantConfigureRoutes, ccm.ConfigureCloudRoutes)
			assert.Equal(t, tc.wantControllers, ccm.Controllers)
		})
	}
}
