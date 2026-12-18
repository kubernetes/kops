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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/kops/pkg/apis/kops"
)

func newTestInstanceGroup(name string, role kops.InstanceGroupRole, hosted []kops.ClusterComponent, services []kops.WellKnownService) *kops.InstanceGroup {
	return &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kops.InstanceGroupSpec{
			Role:                    role,
			HostedComponents:        hosted,
			ServesWellKnownServices: services,
		},
	}
}

func TestServesOnlyLocalScheduler(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{GCE: &kops.GCESpec{}},
		},
	}

	// The internal group hosts the cluster components. Because of this, the cluster uses explicit
	// placement.
	internal := newTestInstanceGroup("internal", kops.InstanceGroupRoleAPIServer,
		[]kops.ClusterComponent{kops.ClusterComponentKopsController, kops.ClusterComponentKopsChannel},
		[]kops.WellKnownService{kops.WellKnownServiceKubeAPIServerInternal})

	grid := []struct {
		name     string
		ig       *kops.InstanceGroup
		others   []*kops.InstanceGroup
		expected bool
	}{
		{
			name:     "kube-apiserver and kube-scheduler with explicit placement elsewhere",
			ig:       newTestInstanceGroup("scheduler", "APIServer,Scheduler", nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: true,
		},
		{
			name:     "kube-apiserver, kube-scheduler and etcd on the same group",
			ig:       newTestInstanceGroup("scheduler", "APIServer,Scheduler,Etcd", nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name:     "no group sets hostedComponents, so the group hosts all components",
			ig:       newTestInstanceGroup("scheduler", "APIServer,Scheduler", nil, nil),
			others:   nil,
			expected: false,
		},
		{
			name: "the group hosts a component",
			ig: newTestInstanceGroup("scheduler", "APIServer,Scheduler",
				[]kops.ClusterComponent{kops.ClusterComponentCloudControllerManager}, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name: "a load balancer sends clients to the group",
			ig: newTestInstanceGroup("scheduler", "APIServer,Scheduler", nil,
				[]kops.WellKnownService{kops.WellKnownServiceKubeAPIServerExternal}),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name:     "the group also runs the kube-controller-manager",
			ig:       newTestInstanceGroup("scheduler", "APIServer,Scheduler,KubeControllerManager", nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name:     "kube-apiserver and kube-controller-manager",
			ig:       newTestInstanceGroup("kcm", "APIServer,KubeControllerManager", nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name:     "full control plane",
			ig:       newTestInstanceGroup("control-plane", kops.InstanceGroupRoleControlPlane, nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
		{
			name:     "kube-scheduler without a kube-apiserver",
			ig:       newTestInstanceGroup("scheduler", kops.InstanceGroupRoleScheduler, nil, nil),
			others:   []*kops.InstanceGroup{internal},
			expected: false,
		},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			all := append(slices.Clone(g.others), g.ig)
			if actual := servesOnlyLocalScheduler(cluster, all, g.ig); actual != g.expected {
				t.Errorf("servesOnlyLocalScheduler() = %v, expected %v", actual, g.expected)
			}
		})
	}
}

func TestSchedulerOnlyWatchCacheSizes(t *testing.T) {
	t.Run("no user sizes", func(t *testing.T) {
		sizes := schedulerOnlyWatchCacheSizes(nil)

		expectedCount := len(builtInStoredResources) - schedulerWatchedResources.Len()
		if len(sizes) != expectedCount {
			t.Errorf("got %d entries, expected %d: %v", len(sizes), expectedCount, sizes)
		}
		for _, entry := range sizes {
			resource, size, found := strings.Cut(entry, "#")
			if !found || size != "0" {
				t.Errorf("entry %q must have the size 0", entry)
			}
			if schedulerWatchedResources.Has(resource) {
				t.Errorf("entry %q disables the cache for a resource that kube-scheduler watches", entry)
			}
		}
		// kube-scheduler only writes these resources, so they must not keep a cache.
		for _, expected := range []string{"events#0", "events.events.k8s.io#0", "leases.coordination.k8s.io#0", "secrets#0"} {
			if !slices.Contains(sizes, expected) {
				t.Errorf("expected entry %q in %v", expected, sizes)
			}
		}
	})

	t.Run("user sizes have priority", func(t *testing.T) {
		userSizes := []string{"secrets#100", "Pods#0", " leases.coordination.k8s.io #0"}
		sizes := schedulerOnlyWatchCacheSizes(userSizes)

		if !slices.Equal(sizes[:len(userSizes)], userSizes) {
			t.Errorf("user entries must come first and stay the same, got %v", sizes[:len(userSizes)])
		}
		for _, entry := range sizes[len(userSizes):] {
			resource, _, _ := strings.Cut(entry, "#")
			if resource == "secrets" || resource == "leases.coordination.k8s.io" {
				t.Errorf("entry %q duplicates a user entry", entry)
			}
		}
		if !slices.Equal(userSizes, []string{"secrets#100", "Pods#0", " leases.coordination.k8s.io #0"}) {
			t.Errorf("the function must not change its input, got %v", userSizes)
		}
	})
}

func TestWatchCacheResourceLists(t *testing.T) {
	builtIn := sets.New(builtInStoredResources...)
	if builtIn.Len() != len(builtInStoredResources) {
		t.Errorf("builtInStoredResources has duplicate entries")
	}
	for _, resource := range sets.List(schedulerWatchedResources) {
		if !builtIn.Has(resource) {
			t.Errorf("kube-scheduler resource %q is not in builtInStoredResources", resource)
		}
	}
	for _, resource := range builtInStoredResources {
		if resource != strings.ToLower(resource) || strings.ContainsAny(resource, "#/ ") {
			t.Errorf("resource %q does not use the --watch-cache-sizes name format", resource)
		}
	}
}

func TestWatchCacheEnabled(t *testing.T) {
	enabled, disabled := true, false
	grid := []struct {
		watchCache *bool
		expected   bool
	}{
		{watchCache: nil, expected: true},
		{watchCache: &enabled, expected: true},
		{watchCache: &disabled, expected: false},
	}
	for _, g := range grid {
		if actual := watchCacheEnabled(&kops.KubeAPIServerConfig{WatchCache: g.watchCache}); actual != g.expected {
			t.Errorf("watchCacheEnabled(%v) = %v, expected %v", g.watchCache, actual, g.expected)
		}
	}
}
