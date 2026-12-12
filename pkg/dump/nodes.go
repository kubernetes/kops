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

package dump

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"

	v1 "k8s.io/api/core/v1"
	"k8s.io/kops/pkg/resources"
)

// providerInstance extracts the cloud instance identifier from a Kubernetes
// Node.Spec.ProviderID across all cloud providers supported by kOps. For Azure
// VM Scale Sets, the trailing ordinal is only unique within its scale set, so
// it returns "<vmssName>_<instanceID>" matching resources.Instance.Name.
func providerInstance(id string) string {
	id = strings.TrimRight(id, "/")
	if id == "" || strings.HasSuffix(id, ":") {
		return ""
	}
	tail := id[strings.LastIndexByte(id, '/')+1:]
	if strings.HasPrefix(strings.ToLower(id), "azure://") {
		parts := strings.Split(id, "/")
		n := len(parts)
		if n >= 4 &&
			strings.EqualFold(parts[n-4], "virtualMachineScaleSets") &&
			strings.EqualFold(parts[n-2], "virtualMachines") {
			return parts[n-3] + "_" + tail
		}
	}
	return tail
}

// withGroupInstances enriches cloud with instances or missing IP/role metadata
// reported by CloudInstanceGroups without mutating cloud or changing its stdout
// representation.
func withGroupInstances(cloud *resources.Dump, groups []CloudInstanceGroupDump) *resources.Dump {
	if len(groups) == 0 {
		return cloud
	}

	var out resources.Dump
	if cloud != nil {
		out = *cloud
		out.Instances = slices.Clone(cloud.Instances)
	}

	indices := make(map[string]int, len(out.Instances))
	for i, instance := range out.Instances {
		if instance != nil && instance.Name != "" {
			indices[strings.ToLower(instance.Name)] = i
		}
	}

	for i := range groups {
		for j := range groups[i].Instances {
			m := &groups[i].Instances[j]
			if m.ID == "" {
				continue
			}
			key := strings.ToLower(m.ID)
			index, found := indices[key]
			if found {
				current := out.Instances[index]
				if (m.PrivateIP == "" || len(current.PrivateAddresses) > 0) &&
					(m.ExternalIP == "" || len(current.PublicAddresses) > 0) &&
					(len(m.Roles) == 0 || len(current.Roles) > 0) {
					continue
				}
			}

			instance := resources.Instance{Name: m.ID}
			if found {
				instance = *out.Instances[index]
			}
			if len(instance.PrivateAddresses) == 0 && m.PrivateIP != "" {
				instance.PrivateAddresses = []string{m.PrivateIP}
			}
			if len(instance.PublicAddresses) == 0 && m.ExternalIP != "" {
				instance.PublicAddresses = []string{m.ExternalIP}
			}
			if len(instance.Roles) == 0 {
				instance.Roles = m.Roles
			}

			if found {
				out.Instances[index] = &instance
			} else {
				indices[key] = len(out.Instances)
				out.Instances = append(out.Instances, &instance)
			}
		}
	}
	return &out
}

func firstAddress(addrs []string) string {
	for _, addr := range addrs {
		if ip, err := netip.ParseAddr(addr); err == nil && !ip.IsUnspecified() {
			return addr
		}
	}
	return ""
}

func isControlPlaneOrAPIServer(n *v1.Node, instance *resources.Instance) bool {
	if n != nil {
		for _, role := range []string{"master", "control-plane", "api-server"} {
			if _, ok := n.Labels["node-role.kubernetes.io/"+role]; ok {
				return true
			}
		}
	}
	if instance != nil {
		for _, role := range instance.Roles {
			switch strings.ToLower(role) {
			case "master", "controlplane", "control-plane", "apiserver", "api-server":
				return true
			}
		}
	}
	return false
}

func isBastion(instance *resources.Instance) bool {
	for _, role := range instance.Roles {
		if strings.EqualFold(role, "bastion") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(instance.Name), "bastion")
}

// findBastion selects the SSH jump host and its preferred SSH username from
// cloud inventory, preferring a bastion load balancer, then a public bastion
// instance, then a publicly reachable control-plane instance.
func findBastion(cloud *resources.Dump) (address, user string) {
	if cloud == nil {
		return "", ""
	}

	var bastionIP, bastionUser string
	var controlIP, controlUser string
	for _, instance := range cloud.Instances {
		if instance == nil {
			continue
		}
		ip := firstAddress(instance.PublicAddresses)
		name := strings.ToLower(instance.Name)
		switch {
		case isBastion(instance):
			if bastionIP == "" && ip != "" {
				bastionIP = ip
				if instance.SSHUser != "" {
					bastionUser = instance.SSHUser
				}
			} else if bastionUser == "" && instance.SSHUser != "" {
				bastionUser = instance.SSHUser
			}
		case controlIP == "" && ip != "" &&
			(isControlPlaneOrAPIServer(nil, instance) || strings.Contains(name, "control-plane") || strings.Contains(name, "master")):
			controlIP = ip
			controlUser = instance.SSHUser
		}
	}

	var lbAddress string
	for _, lb := range cloud.LoadBalancers {
		if lb == nil || lb.DNSName == "" {
			continue
		}
		if strings.Contains(strings.ToLower(lb.Name), "bastion") && (lbAddress == "" || lb.DNSName < lbAddress) {
			lbAddress = lb.DNSName
		}
	}

	if lbAddress != "" || bastionIP != "" {
		return cmp.Or(lbAddress, bastionIP), bastionUser
	}
	return controlIP, controlUser
}

type nodeTarget struct {
	name       string
	id         string
	host       string
	user       string
	private    bool
	registered bool
}

func buildNodeTarget(n *v1.Node, instance *resources.Instance) nodeTarget {
	var t nodeTarget
	var external, internal string
	if n != nil {
		t.registered = true
		t.name = n.Name
		t.id = providerInstance(n.Spec.ProviderID)
		for _, addr := range n.Status.Addresses {
			switch addr.Type {
			case v1.NodeExternalIP:
				external = cmp.Or(external, firstAddress([]string{addr.Address}))
			case v1.NodeInternalIP:
				internal = cmp.Or(internal, firstAddress([]string{addr.Address}))
			}
		}
	}
	if instance != nil {
		t.id = cmp.Or(instance.Name, t.id)
		t.user = instance.SSHUser
		if external == "" {
			external = firstAddress(instance.PublicAddresses)
		}
		if internal == "" {
			internal = firstAddress(instance.PrivateAddresses)
		}
	}
	t.host = cmp.Or(external, internal)
	t.private = external == ""
	t.name = cmp.Or(t.name, t.id, t.host)
	return t
}

type nodePlan struct {
	special []nodeTarget
	missing []nodeTarget
	regular []nodeTarget
}

// planNodes matches Kubernetes nodes to cloud instances in three decreasingly
// specific passes (ProviderID, instance name, unique IP address) so a stale
// Node object cannot steal the reused IP of a replacement VM, and classifies
// targets in dump priority order: control plane, unregistered, then regular.
func planNodes(nodes []v1.Node, cloud *resources.Dump) nodePlan {
	var instances []*resources.Instance
	if cloud != nil {
		instances = cloud.Instances
	}

	byName := make(map[string]*resources.Instance, len(instances))
	byIP := make(map[netip.Addr]*resources.Instance, len(instances))
	for _, instance := range instances {
		if instance == nil || isBastion(instance) {
			continue
		}
		if instance.Name != "" {
			byName[strings.ToLower(instance.Name)] = instance
		}
		for _, addrs := range [][]string{instance.PrivateAddresses, instance.PublicAddresses} {
			for _, addr := range addrs {
				ip, err := netip.ParseAddr(addr)
				if err != nil || ip.IsUnspecified() {
					continue
				}
				ip = ip.Unmap()
				// Mark shared/duplicate IPs ambiguous so they never mis-match.
				if prior, found := byIP[ip]; found && prior != instance {
					byIP[ip] = nil
				} else {
					byIP[ip] = instance
				}
			}
		}
	}

	matched := make([]*resources.Instance, len(nodes))
	used := make(map[*resources.Instance]bool, len(instances))
	assign := func(i int, instance *resources.Instance) {
		if instance != nil && !used[instance] {
			matched[i] = instance
			used[instance] = true
		}
	}

	// Pass 1: ProviderID (full string or parsed cloud instance identifier).
	for i := range nodes {
		id := strings.ToLower(nodes[i].Spec.ProviderID)
		if id != "" {
			assign(i, cmp.Or(byName[id], byName[providerInstance(id)]))
		}
	}

	// Pass 2: Kubernetes Node name.
	for i := range nodes {
		if matched[i] == nil {
			assign(i, byName[strings.ToLower(nodes[i].Name)])
		}
	}

	// Pass 3: Unique IP address, then partition into control plane vs regular.
	var plan nodePlan
	for i := range nodes {
		n := &nodes[i]
		if matched[i] == nil {
			for _, addr := range n.Status.Addresses {
				ip, err := netip.ParseAddr(addr.Address)
				if err != nil {
					continue
				}
				assign(i, byIP[ip.Unmap()])
				if matched[i] != nil {
					break
				}
			}
		}
		t := buildNodeTarget(n, matched[i])
		if isControlPlaneOrAPIServer(n, matched[i]) {
			plan.special = append(plan.special, t)
		} else {
			plan.regular = append(plan.regular, t)
		}
	}

	// Unmatched cloud instances are unregistered nodes.
	for _, instance := range instances {
		if instance == nil || used[instance] || isBastion(instance) {
			continue
		}
		if instance.Name != "" && byName[strings.ToLower(instance.Name)] != instance {
			continue
		}
		plan.missing = append(plan.missing, buildNodeTarget(nil, instance))
	}
	return plan
}
