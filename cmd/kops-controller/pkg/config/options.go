/*
Copyright 2019 The Kubernetes Authors.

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

package config

import (
	"k8s.io/kops/pkg/bootstrap/awsbootstrap"
	"k8s.io/kops/pkg/bootstrap/pkibootstrap"
	"k8s.io/kops/upup/pkg/fi/cloudup/azure"
	"k8s.io/kops/upup/pkg/fi/cloudup/do"
	gcetpm "k8s.io/kops/upup/pkg/fi/cloudup/gce/tpm"
	"k8s.io/kops/upup/pkg/fi/cloudup/hetzner"
	"k8s.io/kops/upup/pkg/fi/cloudup/linode"
	"k8s.io/kops/upup/pkg/fi/cloudup/openstack"
	"k8s.io/kops/upup/pkg/fi/cloudup/scaleway"
)

type Options struct {
	ClusterName           string         `json:"clusterName,omitempty"`
	Cloud                 string         `json:"cloud,omitempty"`
	ConfigBase            string         `json:"configBase,omitempty"`
	SecretStore           string         `json:"secretStore,omitempty"`
	Server                *ServerOptions `json:"server,omitempty"`
	CacheNodeidentityInfo bool           `json:"cacheNodeidentityInfo,omitempty"`

	// EnableCloudIPAM enables the cloud IPAM controller.
	EnableCloudIPAM bool `json:"enableCloudIPAM,omitempty"`

	// CAPI configures Cluster API (CAPI) support.
	CAPI *CAPIOptions `json:"capi,omitempty"`

	// AutoRepair configures active node auto-repair in ClusterReconciler.
	AutoRepair *AutoRepairOptions `json:"autoRepair,omitempty"`

	// ControlPlaneAutoscaler configures live node-count-driven control-plane replica sizing.
	ControlPlaneAutoscaler *ControlPlaneAutoscalerOptions `json:"controlPlaneAutoscaler,omitempty"`
}

type AutoRepairOptions struct {
	Enabled             bool `json:"enabled,omitempty"`
	NotReadyGraceSec    int  `json:"notReadyGraceSec,omitempty"`
	MaxRepairsPerCycle  int  `json:"maxRepairsPerCycle,omitempty"`
}

type ControlPlaneAutoscalerOptions struct {
	Enabled             bool `json:"enabled,omitempty"`
	MinReplicas         int  `json:"minReplicas,omitempty"`
	MaxReplicas         int  `json:"maxReplicas,omitempty"`
	NodesPerReplica     int  `json:"nodesPerReplica,omitempty"`
	ScaleDownCooldownS  int  `json:"scaleDownCooldownSec,omitempty"`
}

func (o *Options) PopulateDefaults() {
}

type CAPIOptions struct {
	// Enabled specifies whether CAPI support is enabled.
	Enabled *bool `json:"enabled,omitempty"`
}

// IsEnabled returns true if CAPI support is enabled.
func (o *CAPIOptions) IsEnabled() bool {
	if o == nil || o.Enabled == nil {
		return false
	}
	return *o.Enabled
}

type ServerOptions struct {
	// Listen is the network endpoint (ip and port) we should listen on.
	Listen string

	// Provider is the cloud provider.
	Provider ServerProviderOptions `json:"provider"`

	// PKI configures private/public key node authentication.
	PKI *pkibootstrap.Options `json:"pki,omitempty"`

	// ServerKeyPath is the path to our TLS serving private key.
	ServerKeyPath string `json:"serverKeyPath,omitempty"`
	// ServerCertificatePath is the path to our TLS serving certificate.
	ServerCertificatePath string `json:"serverCertificatePath,omitempty"`

	// CABasePath is a base of the path to CA certificate and key files.
	CABasePath string `json:"caBasePath"`
	// SigningCAs is the list of active signing CAs.
	SigningCAs []string `json:"signingCAs"`
	// CertNames is the list of active certificate names.
	CertNames []string `json:"certNames"`
	// RegionalEndpoints lists multi-region kops-controller bootstrap endpoints for regional failover.
	RegionalEndpoints []RegionalEndpointOptions `json:"regionalEndpoints,omitempty"`

	// MaxConcurrentBootstraps caps simultaneous /bootstrap requests when > 0 (disabled when 0).
	MaxConcurrentBootstraps int `json:"maxConcurrentBootstraps,omitempty"`
	// PerIPBootstrapQPS enables per-source-IP rate limiting when > 0. Disabled by default so
	// NAT/proxy-fronted 10k-node join bursts are not throttled on a shared source IP.
	PerIPBootstrapQPS float64 `json:"perIPBootstrapQPS,omitempty"`
	// PerIPBootstrapBurst sets the token-bucket burst when PerIPBootstrapQPS > 0.
	PerIPBootstrapBurst int `json:"perIPBootstrapBurst,omitempty"`
}

type RegionalEndpointOptions struct {
	Region   string `json:"region"`
	Address  string `json:"address"`
	Priority int    `json:"priority,omitempty"`
	Healthy  *bool  `json:"healthy,omitempty"`
}

type ServerProviderOptions struct {
	AWS          *awsbootstrap.AWSVerifierOptions    `json:"aws,omitempty"`
	GCE          *gcetpm.TPMVerifierOptions          `json:"gce,omitempty"`
	Hetzner      *hetzner.HetznerVerifierOptions     `json:"hetzner,omitempty"`
	OpenStack    *openstack.OpenStackVerifierOptions `json:"openstack,omitempty"`
	DigitalOcean *do.DigitalOceanVerifierOptions     `json:"do,omitempty"`
	Scaleway     *scaleway.ScalewayVerifierOptions   `json:"scaleway,omitempty"`
	Azure        *azure.AzureVerifierOptions         `json:"azure,omitempty"`
	Linode       *linode.LinodeVerifierOptions       `json:"linode,omitempty"`
}
