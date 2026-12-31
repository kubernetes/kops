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

package components

import (
	"strconv"

	"k8s.io/kops/pkg/apis/kops"
)

const (
	// AnnotationTargetNodes optionally specifies the planned node count for
	// automatic kube-apiserver inflight and concurrency sizing.
	AnnotationTargetNodes = "kops.k8s.io/target-nodes"
)

// APIServerSizing holds computed kube-apiserver concurrency limits for a target cluster size.
type APIServerSizing struct {
	MaxRequestsInflight         int32
	MaxMutatingRequestsInflight int32
}

// ComputeAPIServerSizing derives kube-apiserver inflight concurrency limits from
// the target node count, scaling smoothly from small clusters through 10k+ nodes.
func ComputeAPIServerSizing(targetNodes int) APIServerSizing {
	switch {
	case targetNodes >= 5000:
		return APIServerSizing{MaxRequestsInflight: 3000, MaxMutatingRequestsInflight: 1500}
	case targetNodes >= 1000:
		return APIServerSizing{MaxRequestsInflight: 1600, MaxMutatingRequestsInflight: 800}
	case targetNodes >= 250:
		return APIServerSizing{MaxRequestsInflight: 800, MaxMutatingRequestsInflight: 400}
	default:
		return APIServerSizing{MaxRequestsInflight: 400, MaxMutatingRequestsInflight: 200}
	}
}

// ApplyAPIServerAutoSizing populates unset kube-apiserver inflight flags when
// the cluster declares AnnotationTargetNodes. Explicit user values are never overwritten.
func ApplyAPIServerAutoSizing(cluster *kops.Cluster) {
	if cluster == nil || cluster.Annotations == nil {
		return
	}
	raw, ok := cluster.Annotations[AnnotationTargetNodes]
	if !ok || raw == "" {
		return
	}
	targetNodes, err := strconv.Atoi(raw)
	if err != nil || targetNodes <= 0 {
		return
	}
	if cluster.Spec.KubeAPIServer == nil {
		cluster.Spec.KubeAPIServer = &kops.KubeAPIServerConfig{}
	}
	sizing := ComputeAPIServerSizing(targetNodes)
	if cluster.Spec.KubeAPIServer.MaxRequestsInflight == 0 {
		cluster.Spec.KubeAPIServer.MaxRequestsInflight = sizing.MaxRequestsInflight
	}
	if cluster.Spec.KubeAPIServer.MaxMutatingRequestsInflight == 0 {
		cluster.Spec.KubeAPIServer.MaxMutatingRequestsInflight = sizing.MaxMutatingRequestsInflight
	}
}
