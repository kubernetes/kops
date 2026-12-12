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

	// MetricsAddress is the bind address for Prometheus metrics (defaults to loopback 127.0.0.1:4008).
	// Set to "0" to disable metrics serving.
	MetricsAddress string `json:"metricsAddress,omitempty"`

	// HealthProbeAddress is the bind address for /healthz and /readyz probes (defaults to loopback 127.0.0.1:4007).
	// Set to "0" to disable the probe server.
	HealthProbeAddress string `json:"healthProbeAddress,omitempty"`

	// MaxConcurrentReconciles controls worker concurrency per controller (defaults to 10).
	MaxConcurrentReconciles int `json:"maxConcurrentReconciles,omitempty"`

	// CloudAPIRateLimitQPS caps cloud API requests per second per controller via a backpressure token bucket (defaults to 20).
	CloudAPIRateLimitQPS float64 `json:"cloudAPIRateLimitQPS,omitempty"`

	// CloudAPIRateLimitBurst caps cloud API burst size per controller (defaults to 40).
	CloudAPIRateLimitBurst int `json:"cloudAPIRateLimitBurst,omitempty"`
}

func (o *Options) PopulateDefaults() {
	if o.MaxConcurrentReconciles == 0 {
		o.MaxConcurrentReconciles = 10
	}
	if o.CloudAPIRateLimitQPS == 0 {
		o.CloudAPIRateLimitQPS = 20
	}
	if o.CloudAPIRateLimitBurst == 0 {
		o.CloudAPIRateLimitBurst = 40
	}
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

	// CertValidityHours sets the base lifetime in hours for issued node certificates.
	// Defaults to 455*24 hours if unset; up to 30*24 hours of per-node jitter is added
	// (or 10% of CertValidityHours when CertValidityHours < 300*24).
	CertValidityHours uint32 `json:"certValidityHours,omitempty"`

	// MaxConcurrentBootstraps limits in-flight /bootstrap requests before DAGOR overload shedding returns 429 (defaults to 64).
	MaxConcurrentBootstraps int `json:"maxConcurrentBootstraps,omitempty"`

	// MaxBootstrapQueueWaitMs is the queuing delay threshold in milliseconds above which excess requests are shed (defaults to 250).
	MaxBootstrapQueueWaitMs int `json:"maxBootstrapQueueWaitMs,omitempty"`

	// PerIPBootstrapQPS caps /bootstrap requests per second per client IP (defaults to 5).
	PerIPBootstrapQPS float64 `json:"perIPBootstrapQPS,omitempty"`

	// PerIPBootstrapBurst caps /bootstrap burst per client IP (defaults to 15).
	PerIPBootstrapBurst int `json:"perIPBootstrapBurst,omitempty"`

	// ShutdownDrainSeconds is the lame-duck delay after flipping /healthz to 503 before closing connections (defaults to 5).
	ShutdownDrainSeconds int `json:"shutdownDrainSeconds,omitempty"`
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
