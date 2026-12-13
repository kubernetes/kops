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

package gcemodel

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gcetasks"
)

func TestNetworkModelBuilderPerRegionNAT(t *testing.T) {
	cluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
		Spec: kops.ClusterSpec{
			Networking: kops.NetworkingSpec{
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "us-central1", Region: "us-central1", Type: kops.SubnetTypePrivate, CIDR: "10.0.0.0/20"},
					{Name: "us-east1", Region: "us-east1", Type: kops.SubnetTypePrivate, CIDR: "10.0.16.0/20"},
					{Name: "us-west1", Region: "us-west1", Type: kops.SubnetTypePublic, CIDR: "10.0.32.0/20"},
				},
			},
		},
	}

	b := &NetworkModelBuilder{
		GCEModelContext: &GCEModelContext{
			KopsModelContext: &model.KopsModelContext{
				Cluster: cluster,
				Region:  "us-central1",
			},
		},
	}

	ctx := &fi.CloudupModelBuilderContext{
		Tasks: make(map[string]fi.CloudupTask),
	}
	require.NoError(t, b.Build(ctx))

	routers := make(map[string]*gcetasks.Router)
	for _, task := range ctx.Tasks {
		if r, ok := task.(*gcetasks.Router); ok {
			routers[fi.ValueOf(r.Region)] = r
		}
	}

	require.Len(t, routers, 2)
	assert.Equal(t, b.NameForRouter("nat"), fi.ValueOf(routers["us-central1"].Name))
	assert.Len(t, routers["us-central1"].Subnetworks, 1)
	assert.Equal(t, b.NameForRouter("nat-us-east1"), fi.ValueOf(routers["us-east1"].Name))
	assert.Len(t, routers["us-east1"].Subnetworks, 1)
}

func TestNetworkModelBuilderNonPrimaryOnlyPrivateNAT(t *testing.T) {
	cluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
		Spec: kops.ClusterSpec{
			Networking: kops.NetworkingSpec{
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "us-central1", Region: "us-central1", Type: kops.SubnetTypePublic, CIDR: "10.0.0.0/20"},
					{Name: "us-east1", Region: "us-east1", Type: kops.SubnetTypePrivate, CIDR: "10.0.16.0/20"},
				},
			},
		},
	}

	b := &NetworkModelBuilder{
		GCEModelContext: &GCEModelContext{
			KopsModelContext: &model.KopsModelContext{
				Cluster: cluster,
				Region:  "us-central1",
			},
		},
	}

	ctx := &fi.CloudupModelBuilderContext{
		Tasks: make(map[string]fi.CloudupTask),
	}
	require.NoError(t, b.Build(ctx))

	var routers []*gcetasks.Router
	for _, task := range ctx.Tasks {
		if r, ok := task.(*gcetasks.Router); ok {
			routers = append(routers, r)
		}
	}

	require.Len(t, routers, 1)
	assert.Equal(t, "us-east1", fi.ValueOf(routers[0].Region))
	assert.Equal(t, b.NameForRouter("nat-us-east1"), fi.ValueOf(routers[0].Name))
}
