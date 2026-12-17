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

package distributions

import (
	"fmt"
	"os"
	"strings"

	"k8s.io/klog/v2"
)

// Distribution represents a particular version of an operating system.
// This enables OS-dependent logic.
type Distribution struct {
	// packageFormat is the packaging format used by this distro; either deb or rpm, or "" for immutable OSes
	packageFormat string

	// project is the entity that produces the distribution e.g. "debian" or "ubuntu" or "rhel" or "centos"
	project string

	// id is the name of the actual distribution version e.g. "buster" or "xenial"
	id string

	// version is a numeric identifier for comparison purposes within a particular project
	version float32
}

var (
	// Debian-family distros
	DistributionDebian11   = Distribution{packageFormat: "deb", project: "debian", id: "bullseye", version: 11}
	DistributionDebian12   = Distribution{packageFormat: "deb", project: "debian", id: "bookworm", version: 12}
	DistributionDebian13   = Distribution{packageFormat: "deb", project: "debian", id: "trixie", version: 13}
	DistributionUbuntu2204 = Distribution{packageFormat: "deb", project: "ubuntu", id: "jammy", version: 22.04}
	DistributionUbuntu2404 = Distribution{packageFormat: "deb", project: "ubuntu", id: "noble", version: 24.04}
	DistributionUbuntu2510 = Distribution{packageFormat: "deb", project: "ubuntu", id: "questing", version: 25.10}
	DistributionUbuntu2604 = Distribution{packageFormat: "deb", project: "ubuntu", id: "resolute", version: 26.04}
	DistributionUbuntu2610 = Distribution{packageFormat: "deb", project: "ubuntu", id: "stonking", version: 26.10}

	// Redhat-family distros
	DistributionRhel8           = Distribution{packageFormat: "rpm", project: "rhel", id: "rhel8", version: 8}
	DistributionRhel9           = Distribution{packageFormat: "rpm", project: "rhel", id: "rhel9", version: 9}
	DistributionRhel10          = Distribution{packageFormat: "rpm", project: "rhel", id: "rhel10", version: 10}
	DistributionCentOS9         = Distribution{packageFormat: "rpm", project: "centos", id: "centos", version: 9}
	DistributionCentOS10        = Distribution{packageFormat: "rpm", project: "centos", id: "centos", version: 10}
	DistributionRocky8          = Distribution{packageFormat: "rpm", project: "rocky", id: "rocky8", version: 8}
	DistributionRocky9          = Distribution{packageFormat: "rpm", project: "rocky", id: "rocky9", version: 9}
	DistributionRocky10         = Distribution{packageFormat: "rpm", project: "rocky", id: "rocky10", version: 10}
	DistributionFedora41        = Distribution{packageFormat: "rpm", project: "fedora", id: "fedora41", version: 41}
	DistributionFedora42        = Distribution{packageFormat: "rpm", project: "fedora", id: "fedora42", version: 42}
	DistributionFedora43        = Distribution{packageFormat: "rpm", project: "fedora", id: "fedora43", version: 43}
	DistributionFedora44        = Distribution{packageFormat: "rpm", project: "fedora", id: "fedora44", version: 44}
	DistributionAmazonLinux2023 = Distribution{packageFormat: "rpm", project: "amazonlinux", id: "amzn", version: 2023}
	DistributionAmazonLinux2027 = Distribution{packageFormat: "rpm", project: "amazonlinux", id: "amzn", version: 2027}

	// Immutable distros
	DistributionFlatcar     = Distribution{packageFormat: "", project: "flatcar", id: "flatcar", version: 0}
	DistributionContainerOS = Distribution{packageFormat: "", project: "containeros", id: "containeros", version: 0}
)

// IsDebianFamily returns true if this distribution uses deb packages and generally follows debian package names
func (d *Distribution) IsDebianFamily() bool {
	return d.packageFormat == "deb"
}

// IsDebian returns true if this distribution is Debian
func (d *Distribution) IsDebian() bool {
	return d.project == "debian"
}

// IsUbuntu returns true if this distribution is Ubuntu (but not debian)
func (d *Distribution) IsUbuntu() bool {
	return d.project == "ubuntu"
}

// IsAmazonLinux returns true if this distribution is Amazon Linux
func (d *Distribution) IsAmazonLinux() bool {
	return d.project == "amazonlinux"
}

// IsRHELFamily returns true if this distribution uses rpm packages and generally follows rhel package names
func (d *Distribution) IsRHELFamily() bool {
	return d.packageFormat == "rpm"
}

// HasDNF returns true if this distribution uses dnf
func (d *Distribution) HasDNF() bool {
	if !d.IsRHELFamily() {
		return false
	}
	// All our RHEL distros support DNF at this point, it seems
	switch d.project {
	case "rhel":
		return d.version >= 8
	case "rocky":
		return d.version >= 8
	case "centos":
		return d.version >= 8
	case "fedora":
		return d.version >= 22
	case "amazonlinux":
		return true
	default:
		klog.Warningf("unknown project for HasDNF (%q), assuming does support dnf", d.project)
		return true
	}
}

// DefaultSSHUser returns the primary login for a known distribution name,
// cloud image name or Kubernetes Node OSImage. Provider-specific accounts
// take precedence over this convention.
func DefaultSSHUser(image string) string {
	name := strings.ToLower(strings.TrimSpace(image))
	switch {
	case strings.HasPrefix(name, "amazon linux "):
		name = "amazonlinux"
	case strings.HasPrefix(name, "red hat enterprise linux"):
		name = "rhel"
	case strings.HasPrefix(name, "fedora coreos"):
		return "core"
	}
	if i := strings.IndexAny(name, " -_/"); i >= 0 {
		name = name[:i]
	}
	switch name {
	case "amzn", "al2023", "al2027":
		name = "amazonlinux"
	case "fedora":
		return "fedora"
	}
	return primaryUser(name)
}

func primaryUser(project string) string {
	switch project {
	case "debian":
		return "admin"
	case "ubuntu", "centos", "rocky":
		return project
	case "rhel", "amazonlinux":
		return "ec2-user"
	case "flatcar":
		return "core"
	default:
		return ""
	}
}

// DefaultUsers returns the name of the system users for this distribution.
func (d *Distribution) DefaultUsers() ([]string, error) {
	user := primaryUser(d.project)
	if user == "" {
		return nil, fmt.Errorf("unknown distro %v", d)
	}
	if d.IsDebianFamily() {
		return []string{user, "root"}, nil
	}
	return []string{user}, nil
}

// HasLoopbackEtcResolvConf is true if systemd-resolved has put the loopback address 127.0.0.53 as a nameserver in /etc/resolv.conf
// See https://github.com/coredns/coredns/blob/master/plugin/loop/README.md#troubleshooting-loops-in-kubernetes-clusters
func (d *Distribution) HasLoopbackEtcResolvConf() bool {
	switch d.project {
	case "ubuntu", "flatcar":
		return true
	default:
		if _, err := os.Stat("/run/systemd/resolve/resolv.conf"); err == nil {
			return true
		}
		return false
	}
}

// Version returns the (project scoped) numeric version
func (d *Distribution) Version() float32 {
	return d.version
}

// ForceNftables returns true if this distribution requires nftables proxy mode
// for kube-proxy. On these distributions, iptables mode is not functional because the
// necessary kernel modules (nf_conntrack) are not available.
// Keep this logic aligned with PackagesBuilder in nodeup/pkg/model/packages.go.
func (d *Distribution) ForceNftables() bool {
	if !d.IsRHELFamily() {
		return false
	}

	// These distros have working iptables or iptables-nft
	switch *d {
	case DistributionAmazonLinux2023, DistributionAmazonLinux2027:
		return false
	case DistributionRhel8, DistributionRhel9:
		return false
	case DistributionRocky8, DistributionRocky9:
		return false
	case DistributionCentOS9:
		return false
	}

	// All other RHEL family distros (RHEL10+, Rocky10+, CentOS10+, Fedora, etc.)
	// require nftables because iptables is deprecated and the necessary
	// kernel modules (nf_conntrack) may not be available.
	return true
}
