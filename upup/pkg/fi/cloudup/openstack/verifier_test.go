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
	"errors"
	"net/http"
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack/openstackmetadata"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type fakeNodeClient struct {
	client.Client
	nodes map[string]*corev1.Node
}

func (f *fakeNodeClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	n, ok := f.nodes[key.Name]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "nodes"}, key.Name)
	}
	*obj.(*corev1.Node) = *n
	return nil
}

func TestOpenStackVerifierConstructorValidation(t *testing.T) {
	kubeClient := &fakeNodeClient{}

	if _, err := NewOpenstackVerifier(context.Background(), nil, kubeClient); err == nil {
		t.Fatal("expected error for nil options")
	}
	if _, err := NewOpenstackVerifier(context.Background(), &OpenStackVerifierOptions{}, kubeClient); err == nil {
		t.Fatal("expected error for empty clusterName")
	}
	if _, err := NewOpenstackVerifier(context.Background(), &OpenStackVerifierOptions{ClusterName: "cluster.example.com"}, nil); err == nil {
		t.Fatal("expected error for nil kubeClient")
	}
}

func TestOpenStackVerifierVerifyToken(t *testing.T) {
	clusterName := "cluster.example.com"

	makeServer := func(metadata map[string]string) *servers.Server {
		return &servers.Server{
			ID:       "srv-1",
			Name:     "node-1",
			Metadata: metadata,
			Addresses: map[string]any{
				"private": []map[string]any{
					{"addr": "10.0.0.5"},
				},
			},
		}
	}

	req := &http.Request{RemoteAddr: "10.0.0.5:12345"}

	t.Run("matching cluster metadata", func(t *testing.T) {
		v := &openstackVerifier{
			clusterName: clusterName,
			getServer: func(ctx context.Context, serverID string) (*servers.Server, error) {
				return makeServer(map[string]string{
					TagClusterName:       clusterName,
					TagKopsInstanceGroup: "nodes",
				}), nil
			},
			kubeClient: &fakeNodeClient{},
		}
		res, err := v.VerifyToken(context.Background(), req, openstackmetadata.OpenstackAuthenticationTokenPrefix+"srv-1", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.NodeName != "node-1" || res.InstanceGroupName != "nodes" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("wrong cluster metadata rejected before k8s query", func(t *testing.T) {
		v := &openstackVerifier{
			clusterName: clusterName,
			getServer: func(ctx context.Context, serverID string) (*servers.Server, error) {
				return makeServer(map[string]string{TagClusterName: "other.example.com"}), nil
			},
			kubeClient: nil, // panics if queried
		}
		if _, err := v.VerifyToken(context.Background(), req, openstackmetadata.OpenstackAuthenticationTokenPrefix+"srv-1", nil); err == nil {
			t.Fatal("expected error for wrong cluster metadata")
		}
	})

	t.Run("missing cluster metadata rejected", func(t *testing.T) {
		v := &openstackVerifier{
			clusterName: clusterName,
			getServer: func(ctx context.Context, serverID string) (*servers.Server, error) {
				return makeServer(map[string]string{}), nil
			},
			kubeClient: nil,
		}
		if _, err := v.VerifyToken(context.Background(), req, openstackmetadata.OpenstackAuthenticationTokenPrefix+"srv-1", nil); err == nil {
			t.Fatal("expected error for missing cluster metadata")
		}
	})

	t.Run("existing node returns ErrAlreadyExists", func(t *testing.T) {
		existing := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}}
		v := &openstackVerifier{
			clusterName: clusterName,
			getServer: func(ctx context.Context, serverID string) (*servers.Server, error) {
				return makeServer(map[string]string{TagClusterName: clusterName}), nil
			},
			kubeClient: &fakeNodeClient{nodes: map[string]*corev1.Node{"node-1": existing}},
		}
		_, err := v.VerifyToken(context.Background(), req, openstackmetadata.OpenstackAuthenticationTokenPrefix+"srv-1", nil)
		if !errors.Is(err, bootstrap.ErrAlreadyExists) {
			t.Fatalf("expected ErrAlreadyExists, got %v", err)
		}
	})

	t.Run("bad prefix", func(t *testing.T) {
		v := &openstackVerifier{clusterName: clusterName}
		_, err := v.VerifyToken(context.Background(), req, "x-other srv-1", nil)
		if !errors.Is(err, bootstrap.ErrNotThisVerifier) {
			t.Fatalf("expected ErrNotThisVerifier, got %v", err)
		}
	})
}
