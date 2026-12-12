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

package scaleway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/scaleway/scaleway-sdk-go/api/instance/v1"
	ipam "github.com/scaleway/scaleway-sdk-go/api/ipam/v1alpha1"
	"github.com/scaleway/scaleway-sdk-go/scw"
	kopsv "k8s.io/kops"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/wellknownports"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway/scalewaymetadata"
)

type ScalewayVerifierOptions struct {
	ClusterName string `json:"clusterName,omitempty"`
}

type scalewayInstanceAPI interface {
	GetServer(req *instance.GetServerRequest, opts ...scw.RequestOption) (*instance.GetServerResponse, error)
}

type scalewayIPAMAPI interface {
	ListIPs(req *ipam.ListIPsRequest, opts ...scw.RequestOption) (*ipam.ListIPsResponse, error)
}

type scalewayVerifier struct {
	clusterName string
	scwClient   *scw.Client
	instanceAPI scalewayInstanceAPI
	ipamAPI     scalewayIPAMAPI
	zone        scw.Zone
	region      scw.Region
}

var _ bootstrap.Verifier = (*scalewayVerifier)(nil)

func NewScalewayVerifier(ctx context.Context, opt *ScalewayVerifierOptions) (bootstrap.Verifier, error) {
	if opt == nil || opt.ClusterName == "" {
		return nil, fmt.Errorf("clusterName is required")
	}

	metadataAPI := instance.NewMetadataAPI()
	metadata, err := metadataAPI.GetMetadata()
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve server metadata: %w", err)
	}
	zone, err := scw.ParseZone(metadata.Location.ZoneID)
	if err != nil {
		return nil, fmt.Errorf("unable to parse Scaleway zone %q: %w", metadata.Location.ZoneID, err)
	}
	region, err := zone.Region()
	if err != nil {
		return nil, fmt.Errorf("unable to determine region from zone %s", zone)
	}

	profile, err := scalewaymetadata.CreateValidScalewayProfile()
	if err != nil {
		return nil, fmt.Errorf("creating client for Scaleway Verifier: %w", err)
	}
	scwClient, err := scw.NewClient(
		scw.WithProfile(profile),
		scw.WithUserAgent(KopsUserAgentPrefix+kopsv.Version),
	)
	if err != nil {
		return nil, err
	}
	return &scalewayVerifier{
		clusterName: opt.ClusterName,
		scwClient:   scwClient,
		instanceAPI: instance.NewAPI(scwClient),
		ipamAPI:     ipam.NewAPI(scwClient),
		zone:        zone,
		region:      region,
	}, nil
}

func (v scalewayVerifier) VerifyToken(ctx context.Context, rawRequest *http.Request, token string, body []byte) (*bootstrap.VerifyResult, error) {
	if !strings.HasPrefix(token, scalewaymetadata.ScalewayAuthenticationTokenPrefix) {
		return nil, bootstrap.ErrNotThisVerifier
	}
	serverID := strings.TrimPrefix(token, scalewaymetadata.ScalewayAuthenticationTokenPrefix)

	serverResponse, err := v.instanceAPI.GetServer(&instance.GetServerRequest{
		ServerID: serverID,
		Zone:     v.zone,
	}, scw.WithContext(ctx))
	if err != nil || serverResponse == nil || serverResponse.Server == nil {
		return nil, fmt.Errorf("failed to get server %s: %w", serverID, err)
	}
	server := serverResponse.Server

	if v.clusterName == "" || ClusterNameFromTags(server.Tags) != v.clusterName {
		return nil, fmt.Errorf("server %q does not belong to cluster %q", serverID, v.clusterName)
	}

	ips, err := v.ipamAPI.ListIPs(&ipam.ListIPsRequest{
		Region:     v.region,
		ResourceID: new(server.ID),
		IsIPv6:     new(false),
		Zonal:      new(v.zone.String()),
	}, scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, fmt.Errorf("failed to get IP for server %q: %w", server.Name, err)
	}
	if ips == nil || ips.TotalCount == 0 || len(ips.IPs) == 0 {
		return nil, fmt.Errorf("no IP found for server %q", server.Name)
	}

	addresses := make([]string, 0, len(ips.IPs))
	challengeEndPoints := make([]string, 0, len(ips.IPs))
	for _, ip := range ips.IPs {
		addresses = append(addresses, ip.Address.IP.String())
		challengeEndPoints = append(challengeEndPoints, net.JoinHostPort(ip.Address.IP.String(), strconv.Itoa(wellknownports.NodeupChallenge)))
	}
	if len(challengeEndPoints) == 0 {
		return nil, fmt.Errorf("cannot determine challenge endpoint for server %q", server.Name)
	}

	result := &bootstrap.VerifyResult{
		NodeName:          server.Name,
		InstanceGroupName: InstanceGroupNameFromTags(server.Tags),
		CertificateNames:  addresses,
		ChallengeEndpoint: challengeEndPoints[0],
	}

	return result, nil
}
