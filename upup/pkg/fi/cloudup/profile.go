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

package cloudup

import (
	"fmt"

	api "k8s.io/kops/pkg/apis/kops"
)

const (
	// ClusterProfileProduction configures hardened private-by-default security,
	// Cilium eBPF networking, encryption at rest, and node health monitoring.
	ClusterProfileProduction = "production"
)

// ApplyProfileOptions applies preset option defaults for the requested cluster
// profile without overriding any fields explicitly provided by the caller.
func ApplyProfileOptions(opt *NewClusterOptions) error {
	switch opt.Profile {
	case "":
		return nil
	case ClusterProfileProduction:
		if opt.Topology == "" {
			opt.Topology = api.TopologyPrivate
		}
		if opt.Networking == "" {
			opt.Networking = "cilium"
		}
		if opt.Authorization == "" {
			opt.Authorization = "RBAC"
		}
		if opt.EncryptEtcdStorage == nil {
			opt.EncryptEtcdStorage = new(true)
		}
		return nil
	default:
		return fmt.Errorf("unknown cluster profile %q (supported: %q)", opt.Profile, ClusterProfileProduction)
	}
}

// ApplyProfileClusterSpec applies hardened production defaults to a newly
// constructed Cluster spec without overwriting explicitly configured fields.
func ApplyProfileClusterSpec(profile string, cluster *api.Cluster) error {
	if profile != ClusterProfileProduction {
		return nil
	}
	if cluster.Annotations == nil {
		cluster.Annotations = map[string]string{}
	}
	if _, ok := cluster.Annotations["kops.k8s.io/etcd-guardrails"]; !ok {
		cluster.Annotations["kops.k8s.io/etcd-guardrails"] = "true"
	}
	if cluster.Spec.KubeAPIServer == nil {
		cluster.Spec.KubeAPIServer = &api.KubeAPIServerConfig{}
	}
	if cluster.Spec.KubeAPIServer.AnonymousAuth == nil {
		cluster.Spec.KubeAPIServer.AnonymousAuth = new(false)
	}
	if cluster.Spec.Kubelet == nil {
		cluster.Spec.Kubelet = &api.KubeletConfigSpec{}
	}
	if cluster.Spec.Kubelet.AnonymousAuth == nil {
		cluster.Spec.Kubelet.AnonymousAuth = new(false)
	}
	if cluster.Spec.NodeProblemDetector == nil {
		cluster.Spec.NodeProblemDetector = &api.NodeProblemDetectorConfig{
			Enabled: new(true),
		}
	} else if cluster.Spec.NodeProblemDetector.Enabled == nil {
		cluster.Spec.NodeProblemDetector.Enabled = new(true)
	}
	if cluster.Spec.Networking.Cilium != nil {
		if cluster.Spec.Networking.Cilium.EnableBPFMasquerade == nil {
			cluster.Spec.Networking.Cilium.EnableBPFMasquerade = new(true)
		}
	}
	if cluster.Spec.CloudProvider.GCE != nil {
		if cluster.Spec.CloudProvider.GCE.UseStartupScript == nil {
			cluster.Spec.CloudProvider.GCE.UseStartupScript = new(false)
		}
	}
	return nil
}
