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

package nodelabels

import (
	v1 "k8s.io/api/core/v1"

	api "k8s.io/kops/pkg/apis/kops"
)

// BuildMandatoryTaints returns the taints that kOps adds to the nodes of the instance group. A
// taint with an empty value is written as <Key>=:<Effect>.
func BuildMandatoryTaints(ig *api.InstanceGroup) []string {
	var taints []string

	if ig.IsControlPlane() {
		taints = append(taints, RoleLabelControlPlane20+"=:"+string(v1.TaintEffectNoSchedule))
	}
	// One taint per role, so a group carrying several roles repels anything that does not
	// tolerate all of them.
	if ig.Spec.Role.HasAPIServer() {
		taints = append(taints, RoleLabelAPIServer16+"=:"+string(v1.TaintEffectNoSchedule))
	}
	if ig.Spec.Role.HasEtcd() {
		taints = append(taints, RoleLabelEtcd+"=:"+string(v1.TaintEffectNoSchedule))
	}
	if ig.Spec.Role.HasKubeControllerManager() {
		taints = append(taints, RoleLabelKubeControllerManager+"=:"+string(v1.TaintEffectNoSchedule))
	}
	if ig.Spec.Role.HasScheduler() {
		taints = append(taints, RoleLabelScheduler+"=:"+string(v1.TaintEffectNoSchedule))
	}
	if ig.Spec.Manager == api.InstanceManagerKarpenter {
		// Karpenter v1 expects this taint as a race guard and removes it once the NodeClaim syncs.
		taints = append(taints, "karpenter.sh/unregistered=:"+string(v1.TaintEffectNoExecute))
	}

	return taints
}
