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

package hetzner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/upup/pkg/fi/cloudup/hetzner/hetznermetadata"
)

type fakeHetznerServerGetter struct {
	server *hcloud.Server
	err    error
}

func (f *fakeHetznerServerGetter) GetByID(ctx context.Context, id int64) (*hcloud.Server, *hcloud.Response, error) {
	return f.server, nil, f.err
}

func TestHetznerVerifierRequiresClusterName(t *testing.T) {
	if _, err := NewHetznerVerifier(nil); err == nil {
		t.Fatal("expected error for nil options")
	}
	if _, err := NewHetznerVerifier(&HetznerVerifierOptions{}); err == nil {
		t.Fatal("expected error for empty clusterName")
	}
}

func TestHetznerVerifierVerifyToken(t *testing.T) {
	clusterName := "cluster.example.com"
	baseServer := func(labels map[string]string) *hcloud.Server {
		return &hcloud.Server{
			ID:     99,
			Name:   "node-1",
			Labels: labels,
			PrivateNet: []hcloud.ServerPrivateNet{
				{IP: net.ParseIP("10.0.0.10")},
			},
		}
	}

	t.Run("matching cluster label", func(t *testing.T) {
		v := &hetznerVerifier{
			opt: HetznerVerifierOptions{ClusterName: clusterName},
			servers: &fakeHetznerServerGetter{
				server: baseServer(map[string]string{
					TagKubernetesClusterName:   clusterName,
					TagKubernetesInstanceGroup: "nodes",
				}),
			},
		}
		res, err := v.VerifyToken(context.Background(), &http.Request{}, hetznermetadata.HetznerAuthenticationTokenPrefix+"99", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.NodeName != "node-1" || res.InstanceGroupName != "nodes" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("wrong cluster label", func(t *testing.T) {
		v := &hetznerVerifier{
			opt: HetznerVerifierOptions{ClusterName: clusterName},
			servers: &fakeHetznerServerGetter{
				server: baseServer(map[string]string{TagKubernetesClusterName: "other.example.com"}),
			},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, hetznermetadata.HetznerAuthenticationTokenPrefix+"99", nil); err == nil {
			t.Fatal("expected error for wrong cluster label")
		}
	})

	t.Run("missing cluster label", func(t *testing.T) {
		v := &hetznerVerifier{
			opt:     HetznerVerifierOptions{ClusterName: clusterName},
			servers: &fakeHetznerServerGetter{server: baseServer(map[string]string{})},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, hetznermetadata.HetznerAuthenticationTokenPrefix+"99", nil); err == nil {
			t.Fatal("expected error for missing cluster label")
		}
	})

	t.Run("bad prefix", func(t *testing.T) {
		v := &hetznerVerifier{opt: HetznerVerifierOptions{ClusterName: clusterName}, servers: &fakeHetznerServerGetter{}}
		_, err := v.VerifyToken(context.Background(), &http.Request{}, "x-other 99", nil)
		if !errors.Is(err, bootstrap.ErrNotThisVerifier) {
			t.Fatalf("expected ErrNotThisVerifier, got %v", err)
		}
	})
}
