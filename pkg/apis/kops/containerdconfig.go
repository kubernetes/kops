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

package kops

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	// NvidiaDefaultDriverPackage is the nvidia driver default version
	NvidiaDefaultDriverPackage = "nvidia-driver-535-server"
	// NvidiaDevicePluginImage is the Nvidia K8s device plugin container image
	NvidiaDevicePluginImage = "nvcr.io/nvidia/k8s-device-plugin:v0.17.3"
	// GVisorDefaultPlatform is the default gVisor execution platform.
	// systrap uses SECCOMP_RET_TRAP/SIGSYS and works in all environments including VMs.
	GVisorDefaultPlatform = "systrap"
	// KataDefaultVersion is the default Kata Containers static release version.
	KataDefaultVersion = "4.4.0"
	// KataDefaultHypervisor is the default Kata Containers hypervisor (Cloud Hypervisor via runtime-rs).
	KataDefaultHypervisor = "clh"
)

// ContainerdConfig is the configuration for containerd
type ContainerdConfig struct {
	// Address of containerd's GRPC server (default "/run/containerd/containerd.sock").
	Address *string `json:"address,omitempty" flag:"address"`
	// ConfigAdditions adds additional config entries to the generated config file.
	// Paths are written to the config as-is, so they must match the schema version of the
	// configured containerd: v2 paths (e.g. plugins."io.containerd.grpc.v1.cri".*) for
	// containerd < 2.0, v3 paths (e.g. plugins."io.containerd.cri.v1.runtime".*) for >= 2.0.
	ConfigAdditions map[string]intstr.IntOrString `json:"configAdditions,omitempty"`
	// ConfigOverride is the complete containerd config file provided by the user.
	ConfigOverride *string `json:"configOverride,omitempty"`
	// Env sets environment variables for the containerd service.
	Env []EnvVar `json:"env,omitempty"`
	// LogLevel controls the logging details [trace, debug, info, warn, error, fatal, panic] (default "info").
	LogLevel *string `json:"logLevel,omitempty" flag:"log-level"`
	// Packages overrides the URL and hash for the packages.
	Packages *PackagesConfig `json:"packages,omitempty"`
	// RegistryMirrors is list of image registries
	RegistryMirrors map[string][]string `json:"registryMirrors,omitempty"`
	// Root directory for persistent data (default "/var/lib/containerd").
	Root *string `json:"root,omitempty" flag:"root"`
	// SkipInstall prevents kOps from installing and modifying containerd in any way (default "false").
	SkipInstall bool `json:"skipInstall,omitempty"`
	// State directory for execution state files (default "/run/containerd").
	State *string `json:"state,omitempty" flag:"state"`
	// Version used to pick the containerd package.
	Version *string `json:"version,omitempty"`
	// NvidiaGPU configures the Nvidia GPU runtime.
	NvidiaGPU *NvidiaGPUConfig `json:"nvidiaGPU,omitempty"`
	// GVisor configures the gVisor (runsc) sandboxed runtime.
	GVisor *GVisorConfig `json:"gvisor,omitempty"`
	// Kata configures the Kata Containers microVM runtime.
	Kata *KataConfig `json:"kata,omitempty"`
	// Runc configures the runc runtime.
	Runc *Runc `json:"runc,omitempty"`
	// SelinuxEnabled enables SELinux support
	SeLinuxEnabled bool `json:"selinuxEnabled,omitempty"`
	// NRI configures the Node Resource Interface.
	NRI *NRIConfig `json:"nri,omitempty"`
	// Enables Kubelet ECR Credential helper to pass credentials to containerd mirrors, to use ECR as a pull-through cache
	UseECRCredentialsForMirrors bool `json:"useECRCredentialsForMirrors,omitempty"`
	// InstallCriCtl installs crictl (default "false").
	InstallCriCtl bool `json:"installCriCtl,omitempty"`
	// InstallNerdCtl installs nerdctl (default "false").
	InstallNerdCtl bool `json:"installNerdCtl,omitempty"`
	// SandboxImage is the image used for the sandbox container.
	SandboxImage *string `json:"sandboxImage,omitempty"`
}

type NRIConfig struct {
	// Enable NRI support in containerd
	Enabled *bool `json:"enabled,omitempty"`
	// PluginRegistrationTimeout is the timeout for plugin registration
	PluginRegistrationTimeout *metav1.Duration `json:"pluginRegistrationTimeout,omitempty"`
	// PluginRequestTimeout is the timeout for a plugin to handle a request
	PluginRequestTimeout *metav1.Duration `json:"pluginRequestTimeout,omitempty"`
}

type NvidiaGPUConfig struct {
	// Package is the name of the nvidia driver package that will be installed.
	// Default is "nvidia-driver-535-server".
	DriverPackage string `json:"package,omitempty"`
	// Enabled determines if kOps will install the Nvidia GPU runtime and drivers.
	// They will only be installed on instances that has an Nvidia GPU.
	Enabled *bool `json:"enabled,omitempty"`
	// Image defines the container image used to deploy the Nvidia Kubernetes Device Plugin.
	DevicePluginImage string `json:"image,omitempty"`
	// DCGMExporterConfig configures the DCGM exporter
	DCGMExporter *DCGMExporterConfig `json:"dcgmExporter,omitempty"`
}

// DCGMExporterConfig configures the DCGM exporter.
// Only the DCGMExporterConfig in the cluster level takes effect. Configurations on the Instance Group are ignored.
type DCGMExporterConfig struct {
	// Enabled determines if kOps will install the DCGM exporter
	Enabled bool `json:"enabled,omitempty"`
}

type Runc struct {
	// Version used to pick the runc package.
	Version *string `json:"version,omitempty"`
	// Packages overrides the URL and hash for the packages.
	Packages *PackagesConfig `json:"packages,omitempty"`
}

// GVisorConfig configures the gVisor sandboxed container runtime.
// When enabled, kOps installs runsc and containerd-shim-runsc-v1,
// registers the "runsc" runtime handler in containerd, and deploys
// a Kubernetes RuntimeClass named "gvisor".
type GVisorConfig struct {
	// Enabled determines if kOps will install the gVisor runtime.
	Enabled *bool `json:"enabled,omitempty"`
	// Platform is the gVisor execution platform: "systrap" (default, works
	// everywhere including VMs) or "kvm" (bare-metal with KVM support).
	Platform string `json:"platform,omitempty"`
}

// KataConfig configures the Kata Containers microVM runtime.
// When enabled, kOps installs the Kata Containers static release into /opt/kata,
// registers the "kata" runtime handler in containerd, and deploys a Kubernetes
// RuntimeClass named "kata".
type KataConfig struct {
	// Enabled determines if kOps will install the Kata Containers runtime.
	Enabled *bool `json:"enabled,omitempty"`
	// Version is the Kata Containers static release version to install (default "4.4.0").
	Version *string `json:"version,omitempty"`
	// Packages overrides the URL and hash for the Kata Containers static release archive.
	Packages *PackagesConfig `json:"packages,omitempty"`
	// Hypervisor selects the hypervisor used by Kata Containers: "clh" (default,
	// Cloud Hypervisor) or "qemu".
	Hypervisor string `json:"hypervisor,omitempty"`
}
