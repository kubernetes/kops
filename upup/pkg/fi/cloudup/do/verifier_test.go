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

package do

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/digitalocean/godo"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/upup/pkg/fi/cloudup/do/dometadata"
)

type fakeDropletGetter struct {
	droplet *godo.Droplet
	err     error
}

func (f *fakeDropletGetter) Get(ctx context.Context, dropletID int) (*godo.Droplet, *godo.Response, error) {
	return f.droplet, nil, f.err
}

func TestDOVerifierRequiresClusterName(t *testing.T) {
	if _, err := NewVerifier(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil options")
	}
	if _, err := NewVerifier(context.Background(), &DigitalOceanVerifierOptions{}); err == nil {
		t.Fatal("expected error for empty clusterName")
	}
}

func TestDOVerifierVerifyToken(t *testing.T) {
	clusterName := "cluster.example.com"
	expectedTag := TagKubernetesClusterNamePrefix + ":" + SafeClusterName(clusterName)

	baseDroplet := func(tags []string) *godo.Droplet {
		return &godo.Droplet{
			ID:   42,
			Name: "node-1",
			Tags: tags,
			Networks: &godo.Networks{
				V4: []godo.NetworkV4{
					{IPAddress: "10.0.0.5", Type: "private"},
				},
			},
		}
	}

	t.Run("matching cluster tag", func(t *testing.T) {
		v := &digitalOceanVerifier{
			clusterName: clusterName,
			droplets:    &fakeDropletGetter{droplet: baseDroplet([]string{expectedTag, TagKubernetesInstanceGroup + ":nodes"})},
		}
		res, err := v.VerifyToken(context.Background(), &http.Request{}, dometadata.DOAuthenticationTokenPrefix+"42", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.InstanceGroupName != "nodes" {
			t.Fatalf("expected instance group nodes, got %q", res.InstanceGroupName)
		}
	})

	t.Run("wrong cluster tag", func(t *testing.T) {
		v := &digitalOceanVerifier{
			clusterName: clusterName,
			droplets:    &fakeDropletGetter{droplet: baseDroplet([]string{TagKubernetesClusterNamePrefix + ":" + SafeClusterName("other.example.com")})},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, dometadata.DOAuthenticationTokenPrefix+"42", nil); err == nil {
			t.Fatal("expected error for wrong cluster tag")
		}
	})

	t.Run("missing cluster tag", func(t *testing.T) {
		v := &digitalOceanVerifier{
			clusterName: clusterName,
			droplets:    &fakeDropletGetter{droplet: baseDroplet([]string{TagKubernetesInstanceGroup + ":nodes"})},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, dometadata.DOAuthenticationTokenPrefix+"42", nil); err == nil {
			t.Fatal("expected error for missing cluster tag")
		}
	})

	t.Run("bad prefix", func(t *testing.T) {
		v := &digitalOceanVerifier{clusterName: clusterName, droplets: &fakeDropletGetter{}}
		_, err := v.VerifyToken(context.Background(), &http.Request{}, "x-other 42", nil)
		if !errors.Is(err, bootstrap.ErrNotThisVerifier) {
			t.Fatalf("expected ErrNotThisVerifier, got %v", err)
		}
	})
}
