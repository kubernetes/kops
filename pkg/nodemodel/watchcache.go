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

package nodemodel

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/nodelabels"
)

// The kube-apiserver keeps a watch cache for each resource type. The cache gives list and watch
// requests their data. Each cache uses memory and keeps an etcd watch open.
//
// The --watch-cache-sizes flag can disable the cache for one resource type. The size 0 does this.
// In all supported Kubernetes versions, the kube-apiserver ignores sizes that are more than 0.
// It sets the size of each cache automatically. This is why kOps writes only the size 0.
//
// The resource names use the flag format: the plural name for the core group, and
// <plural name>.<group> for other groups. The API version is not part of the name.

// schedulerWatchedResources are the built-in resources that kube-scheduler lists or watches.
// The kube-apiserver must keep the watch cache for these resources.
//
// This list is from the informers and listers in pkg/scheduler and cmd/kube-scheduler, in
// Kubernetes v1.32 to v1.37. Some plugins and feature gates add resources, so the list includes
// all of them. kube-scheduler also watches configmaps. It reads the
// kube-system/extension-apiserver-authentication ConfigMap for delegated authentication.
//
// kube-scheduler also writes events, pod bindings and leases. The watch cache does not serve
// writes. Leader election reads leases with quorum reads, which go to etcd. This is why these
// resources are not in this list.
var schedulerWatchedResources = sets.New(
	"configmaps",
	"namespaces",
	"nodes",
	"persistentvolumeclaims",
	"persistentvolumes",
	"pods",
	"replicationcontrollers",
	"services",
	"replicasets.apps",
	"statefulsets.apps",
	"poddisruptionbudgets.policy",
	"deviceclasses.resource.k8s.io",
	"devicetaintrules.resource.k8s.io",
	"resourceclaims.resource.k8s.io",
	"resourceslices.resource.k8s.io",
	"compositepodgroups.scheduling.k8s.io",
	"podgroups.scheduling.k8s.io",
	"csidrivers.storage.k8s.io",
	"csinodes.storage.k8s.io",
	"csistoragecapacities.storage.k8s.io",
	"storageclasses.storage.k8s.io",
	"volumeattachments.storage.k8s.io",
)

// builtInStoredResources are the built-in resources that the kube-apiserver keeps in etcd.
// Only these resources can have a watch cache that the flag controls.
//
// This list is from test/integration/etcd/data.go in Kubernetes v1.32 to v1.37. It includes
// alpha and beta resources. An entry for a resource that a version does not serve has no effect.
// A resource that a later version adds is not in the list, so it keeps its watch cache.
//
// Custom resources are not in this list. The flag does not apply to them.
var builtInStoredResources = []string{
	"configmaps",
	"endpoints",
	"events",
	"limitranges",
	"namespaces",
	"nodes",
	"persistentvolumeclaims",
	"persistentvolumes",
	"pods",
	"podtemplates",
	"replicationcontrollers",
	"resourcequotas",
	"secrets",
	"serviceaccounts",
	"services",
	"mutatingadmissionpolicies.admissionregistration.k8s.io",
	"mutatingadmissionpolicybindings.admissionregistration.k8s.io",
	"mutatingwebhookconfigurations.admissionregistration.k8s.io",
	"validatingadmissionpolicies.admissionregistration.k8s.io",
	"validatingadmissionpolicybindings.admissionregistration.k8s.io",
	"validatingwebhookconfigurations.admissionregistration.k8s.io",
	"customresourcedefinitions.apiextensions.k8s.io",
	"apiservices.apiregistration.k8s.io",
	"controllerrevisions.apps",
	"daemonsets.apps",
	"deployments.apps",
	"replicasets.apps",
	"statefulsets.apps",
	"horizontalpodautoscalers.autoscaling",
	"cronjobs.batch",
	"jobs.batch",
	"certificatesigningrequests.certificates.k8s.io",
	"clustertrustbundles.certificates.k8s.io",
	"podcertificaterequests.certificates.k8s.io",
	"leasecandidates.coordination.k8s.io",
	"leases.coordination.k8s.io",
	"endpointslices.discovery.k8s.io",
	"events.events.k8s.io",
	"flowschemas.flowcontrol.apiserver.k8s.io",
	"prioritylevelconfigurations.flowcontrol.apiserver.k8s.io",
	"storageversions.internal.apiserver.k8s.io",
	"evictionrequests.lifecycle.k8s.io",
	"evictions.lifecycle.k8s.io",
	"ingressclasses.networking.k8s.io",
	"ingresses.networking.k8s.io",
	"ipaddresses.networking.k8s.io",
	"networkpolicies.networking.k8s.io",
	"servicecidrs.networking.k8s.io",
	"runtimeclasses.node.k8s.io",
	"poddisruptionbudgets.policy",
	"clusterrolebindings.rbac.authorization.k8s.io",
	"clusterroles.rbac.authorization.k8s.io",
	"rolebindings.rbac.authorization.k8s.io",
	"roles.rbac.authorization.k8s.io",
	"deviceclasses.resource.k8s.io",
	"devicetaintrules.resource.k8s.io",
	"resourceclaims.resource.k8s.io",
	"resourceclaimtemplates.resource.k8s.io",
	"resourcepoolstatusrequests.resource.k8s.io",
	"resourceslices.resource.k8s.io",
	"compositepodgroups.scheduling.k8s.io",
	"podgroups.scheduling.k8s.io",
	"priorityclasses.scheduling.k8s.io",
	"workloads.scheduling.k8s.io",
	"csidrivers.storage.k8s.io",
	"csinodes.storage.k8s.io",
	"csistoragecapacities.storage.k8s.io",
	"storageclasses.storage.k8s.io",
	"volumeattachments.storage.k8s.io",
	"volumeattributesclasses.storage.k8s.io",
	"storageversionmigrations.storagemigration.k8s.io",
}

// watchCacheEnabled shows if the kube-apiserver keeps watch caches. When the watchCache field has
// no value, the caches are on. This is the kube-apiserver default.
func watchCacheEnabled(kubeAPIServer *kops.KubeAPIServerConfig) bool {
	return kubeAPIServer.WatchCache == nil || *kubeAPIServer.WatchCache
}

// servesOnlyLocalScheduler shows if the kube-apiserver of the instance group serves only the
// kube-scheduler on the same instance.
//
// All of these conditions must be true:
//   - The group runs the kube-apiserver and the kube-scheduler.
//   - The group does not run the full control plane, the kube-controller-manager or workloads.
//     These components need more resource types.
//   - The group serves no well-known services. Because of this, no load balancer sends clients
//     to it.
//   - The group hosts no cluster components, for example kops-controller. These components
//     use the local kube-apiserver and need more resource types.
func servesOnlyLocalScheduler(cluster *kops.Cluster, allInstanceGroups []*kops.InstanceGroup, ig *kops.InstanceGroup) bool {
	role := ig.Spec.Role
	if !role.HasAPIServer() || !role.HasScheduler() {
		return false
	}
	if role.HasControlPlane() || role.HasKubeControllerManager() || role.HasNode() {
		return false
	}
	if len(ig.ServedWellKnownServices()) != 0 {
		return false
	}
	// This function also shows which components the group hosts when no group sets
	// spec.hostedComponents. In that condition, each group with a kube-apiserver hosts all of them.
	if len(nodelabels.ChannelsNodeLabels(cluster, allInstanceGroups, ig)) != 0 {
		return false
	}
	return true
}

// schedulerOnlyWatchCacheSizes gives the --watch-cache-sizes value for a kube-apiserver that
// serves only the local kube-scheduler. The value disables the watch cache for each built-in
// resource that kube-scheduler does not list or watch. This decreases the memory of the
// kube-apiserver and the number of etcd watches.
//
// Other clients on the instance, for example the kubelet and kube-proxy, can still read all
// resources. The kube-apiserver sends their requests for these resources to etcd.
//
// The function keeps the entries in userSizes (spec.kubeAPIServer.watchCacheSizes). It does not
// add an entry for a resource that userSizes names. Because of this, the user can change each
// entry.
func schedulerOnlyWatchCacheSizes(userSizes []string) []string {
	userResources := sets.New[string]()
	for _, entry := range userSizes {
		resource, _, _ := strings.Cut(entry, "#")
		userResources.Insert(strings.ToLower(strings.TrimSpace(resource)))
	}

	sizes := slices.Clone(userSizes)
	for _, resource := range builtInStoredResources {
		if schedulerWatchedResources.Has(resource) || userResources.Has(resource) {
			continue
		}
		sizes = append(sizes, resource+"#0")
	}
	return sizes
}
