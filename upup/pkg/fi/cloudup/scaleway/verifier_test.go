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

package scaleway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	ipam "github.com/scaleway/scaleway-sdk-go/api/ipam/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway/scalewaymetadata"
)

type fakeScalewayInstanceAPI struct {
	resp *instance.GetServerResponse
	err  error
}

func (f *fakeScalewayInstanceAPI) GetServer(req *instance.GetServerRequest, opts ...scw.RequestOption) (*instance.GetServerResponse, error) {
	return f.resp, f.err
}

type fakeScalewayIPAMAPI struct {
	resp *ipam.ListIPsResponse
	err  error
}

func (f *fakeScalewayIPAMAPI) ListIPs(req *ipam.ListIPsRequest, opts ...scw.RequestOption) (*ipam.ListIPsResponse, error) {
	return f.resp, f.err
}

func TestScalewayVerifierRequiresClusterName(t *testing.T) {
	if _, err := NewScalewayVerifier(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil options")
	}
	if _, err := NewScalewayVerifier(context.Background(), &ScalewayVerifierOptions{}); err == nil {
		t.Fatal("expected error for empty clusterName")
	}
}

func TestScalewayVerifierVerifyToken(t *testing.T) {
	clusterName := "cluster.example.com"
	ipResp := &ipam.ListIPsResponse{
		TotalCount: 1,
		IPs: []*ipam.IP{
			{Address: scw.IPNet{IPNet: net.IPNet{IP: net.ParseIP("10.0.0.8")}}},
		},
	}

	t.Run("matching cluster tag", func(t *testing.T) {
		v := &scalewayVerifier{
			clusterName: clusterName,
			zone:        scw.ZoneFrPar1,
			region:      scw.RegionFrPar,
			instanceAPI: &fakeScalewayInstanceAPI{
				resp: &instance.GetServerResponse{
					Server: &instance.Server{
						ID:   "srv-1",
						Name: "node-1",
						Tags: []string{
							TagClusterName + "=" + clusterName,
							TagInstanceGroup + "=nodes",
						},
					},
				},
			},
			ipamAPI: &fakeScalewayIPAMAPI{resp: ipResp},
		}
		res, err := v.VerifyToken(context.Background(), &http.Request{}, scalewaymetadata.ScalewayAuthenticationTokenPrefix+"srv-1", nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.NodeName != "node-1" || res.InstanceGroupName != "nodes" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("wrong cluster tag", func(t *testing.T) {
		v := &scalewayVerifier{
			clusterName: clusterName,
			zone:        scw.ZoneFrPar1,
			region:      scw.RegionFrPar,
			instanceAPI: &fakeScalewayInstanceAPI{
				resp: &instance.GetServerResponse{
					Server: &instance.Server{
						ID:   "srv-1",
						Name: "node-1",
						Tags: []string{TagClusterName + "=other.example.com"},
					},
				},
			},
			ipamAPI: &fakeScalewayIPAMAPI{resp: ipResp},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, scalewaymetadata.ScalewayAuthenticationTokenPrefix+"srv-1", nil); err == nil {
			t.Fatal("expected error for wrong cluster tag")
		}
	})

	t.Run("missing cluster tag", func(t *testing.T) {
		v := &scalewayVerifier{
			clusterName: clusterName,
			zone:        scw.ZoneFrPar1,
			region:      scw.RegionFrPar,
			instanceAPI: &fakeScalewayInstanceAPI{
				resp: &instance.GetServerResponse{
					Server: &instance.Server{
						ID:   "srv-1",
						Name: "node-1",
						Tags: []string{TagInstanceGroup + "=nodes"},
					},
				},
			},
			ipamAPI: &fakeScalewayIPAMAPI{resp: ipResp},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, scalewaymetadata.ScalewayAuthenticationTokenPrefix+"srv-1", nil); err == nil {
			t.Fatal("expected error for missing cluster tag")
		}
	})

	t.Run("empty IP list", func(t *testing.T) {
		v := &scalewayVerifier{
			clusterName: clusterName,
			zone:        scw.ZoneFrPar1,
			region:      scw.RegionFrPar,
			instanceAPI: &fakeScalewayInstanceAPI{
				resp: &instance.GetServerResponse{
					Server: &instance.Server{
						ID:   "srv-1",
						Name: "node-1",
						Tags: []string{TagClusterName + "=" + clusterName},
					},
				},
			},
			ipamAPI: &fakeScalewayIPAMAPI{resp: &ipam.ListIPsResponse{TotalCount: 0}},
		}
		if _, err := v.VerifyToken(context.Background(), &http.Request{}, scalewaymetadata.ScalewayAuthenticationTokenPrefix+"srv-1", nil); err == nil {
			t.Fatal("expected error for empty IP list")
		}
	})

	t.Run("bad prefix", func(t *testing.T) {
		v := &scalewayVerifier{clusterName: clusterName}
		_, err := v.VerifyToken(context.Background(), &http.Request{}, "x-other srv-1", nil)
		if !errors.Is(err, bootstrap.ErrNotThisVerifier) {
			t.Fatalf("expected ErrNotThisVerifier, got %v", err)
		}
	})
}
