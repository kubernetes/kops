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

package gce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	compute "google.golang.org/api/compute/v1"
	"google.golang.org/api/option"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/nodelabels"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

// TestNodeLabelsForTags covers the mapping kops-controller uses to label nodes on GCE. The role
// labels BuildNodeLabels computes are applied here, not by the kubelet, so a role missing from
// this mapping is a role whose label never reaches the node.
func TestNodeLabelsForTags(t *testing.T) {
	const clusterName = "testcluster.example.com"

	tag := func(role kops.InstanceGroupRole) string {
		return gce.TagForRole(clusterName, role)
	}

	grid := []struct {
		name string
		tags []string
		want map[string]string
	}{
		{
			name: "control plane",
			tags: []string{tag(kops.InstanceGroupRoleControlPlane)},
			want: map[string]string{nodelabels.RoleLabelControlPlane20: ""},
		},
		{
			name: "node",
			tags: []string{tag(kops.InstanceGroupRoleNode)},
			want: map[string]string{nodelabels.RoleLabelNode16: ""},
		},
		{
			name: "dedicated API server",
			tags: []string{tag(kops.InstanceGroupRoleAPIServer)},
			want: map[string]string{nodelabels.RoleLabelAPIServer16: ""},
		},
		{
			name: "dedicated etcd",
			tags: []string{tag(kops.InstanceGroupRoleEtcd)},
			want: map[string]string{nodelabels.RoleLabelEtcd: ""},
		},
		{
			name: "dedicated scheduler",
			tags: []string{tag(kops.InstanceGroupRoleScheduler)},
			want: map[string]string{nodelabels.RoleLabelScheduler: ""},
		},
		{
			name: "dedicated kube-controller-manager",
			tags: []string{tag(kops.InstanceGroupRoleKubeControllerManager)},
			want: map[string]string{nodelabels.RoleLabelKubeControllerManager: ""},
		},
		{
			// An instance group carrying two roles has a tag for each, and should end up
			// labelled for both.
			name: "scheduler alongside an API server",
			tags: []string{tag(kops.InstanceGroupRoleScheduler), tag(kops.InstanceGroupRoleAPIServer)},
			want: map[string]string{
				nodelabels.RoleLabelScheduler:   "",
				nodelabels.RoleLabelAPIServer16: "",
			},
		},
		{
			name: "kube-controller-manager alongside an API server",
			tags: []string{tag(kops.InstanceGroupRoleKubeControllerManager), tag(kops.InstanceGroupRoleAPIServer)},
			want: map[string]string{
				nodelabels.RoleLabelKubeControllerManager: "",
				nodelabels.RoleLabelAPIServer16:           "",
			},
		},
		{
			name: "bastions are not cluster members",
			tags: []string{tag(kops.InstanceGroupRoleBastion)},
			want: map[string]string{},
		},
		{
			name: "tags from another cluster are ignored",
			tags: []string{gce.TagForRole("other.example.com", kops.InstanceGroupRoleControlPlane)},
			want: map[string]string{},
		},
		{
			name: "unrelated tags are ignored",
			tags: []string{"some-other-tag"},
			want: map[string]string{},
		},
	}

	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			got := nodeLabelsForTags(clusterName, g.tags, "selfLink")
			if !reflect.DeepEqual(got, g.want) {
				t.Errorf("nodeLabelsForTags(%v) = %v, want %v", g.tags, got, g.want)
			}
		})
	}
}

// TestNodeLabelsForTagsCoversEveryRole makes sure no role is silently unlabelled. Adding a role
// without extending the mapping would leave its nodes without a role label, which is how the
// split control plane roles were missed.
func TestNodeLabelsForTagsCoversEveryRole(t *testing.T) {
	const clusterName = "testcluster.example.com"

	for _, role := range kops.AllInstanceGroupRoles {
		if role.HasBastion() {
			// Bastions are deliberately unlabelled; they are not cluster members.
			continue
		}
		labels := nodeLabelsForTags(clusterName, []string{gce.TagForRole(clusterName, role)}, "selfLink")
		if len(labels) == 0 {
			t.Errorf("role %q produces no node label", role)
		}
	}
}

func newFakeGCEService(t *testing.T, handler http.Handler) (*compute.Service, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	svc, err := compute.NewService(context.Background(), option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	if err != nil {
		srv.Close()
		t.Fatalf("compute.NewService: %v", err)
	}
	return svc, srv.Close
}

func newStandardGCEHandler(clusterName, project, zone, instanceName, migName, templateName, igName string, onGetInstance func(r *http.Request)) http.Handler {
	createdBy := fmt.Sprintf("projects/%s/zones/%s/instanceGroupManagers/%s", project, zone, migName)
	templateURL := fmt.Sprintf("projects/%s/global/instanceTemplates/%s", project, templateName)
	roleTag := gce.TagForRole(clusterName, kops.InstanceGroupRoleNode)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances/"+instanceName):
			if onGetInstance != nil {
				onGetInstance(r)
			}
			_ = json.NewEncoder(w).Encode(&compute.Instance{
				Id:       42,
				Name:     instanceName,
				Zone:     fmt.Sprintf("projects/%s/zones/%s", project, zone),
				Status:   "RUNNING",
				SelfLink: fmt.Sprintf("https://www.googleapis.com/compute/v1/projects/%s/zones/%s/instances/%s", project, zone, instanceName),
				Tags:     &compute.Tags{Items: []string{roleTag}},
				Metadata: &compute.Metadata{
					Items: []*compute.MetadataItems{
						{Key: "created-by", Value: &createdBy},
					},
				},
			})
		case strings.Contains(r.URL.Path, "/instanceGroupManagers/"+migName+"/listManagedInstances"):
			_ = json.NewEncoder(w).Encode(&compute.InstanceGroupManagersListManagedInstancesResponse{
				ManagedInstances: []*compute.ManagedInstance{
					{
						Id: 42,
						Version: &compute.ManagedInstanceVersion{
							InstanceTemplate: templateURL,
						},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/instanceTemplates/"+templateName):
			ig := igName
			_ = json.NewEncoder(w).Encode(&compute.InstanceTemplate{
				Name: templateName,
				Properties: &compute.InstanceProperties{
					Metadata: &compute.Metadata{
						Items: []*compute.MetadataItems{
							{Key: MetadataKeyInstanceGroupName, Value: &ig},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
}

func TestIdentifyNodeContextPropagation(t *testing.T) {
	const (
		clusterName  = "testcluster.example.com"
		project      = "test-project"
		zone         = "us-central1-a"
		instanceName = "nodes-1"
	)

	requestStarted := make(chan struct{})
	var requestHits atomic.Int32
	svc, cleanup := newFakeGCEService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestHits.Add(1)
		select {
		case <-requestStarted:
		default:
			close(requestStarted)
		}
		<-r.Context().Done()
	}))
	defer cleanup()

	id := &nodeIdentifier{
		computeService:  svc,
		project:         project,
		clusterName:     clusterName,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        defaultCacheTTL,
		maxCacheEntries: defaultMaxCacheEntries,
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: instanceName},
		Spec:       corev1.NodeSpec{ProviderID: fmt.Sprintf("gce://%s/%s/%s", project, zone, instanceName)},
	}

	t.Run("pre-canceled context fails fast", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := id.IdentifyNode(ctx, node)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("IdentifyNode() error = %v, want context.Canceled", err)
		}
	})

	t.Run("in-flight cancellation aborts Instances.Get", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			_, err := id.IdentifyNode(ctx, node)
			errCh <- err
		}()

		select {
		case <-requestStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for GCE request to start")
		}

		cancel()

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("IdentifyNode() error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("IdentifyNode() did not abort promptly after context cancellation")
		}
	})
}

func TestIdentifyNodeCachingSingleflightAndLabelImmutability(t *testing.T) {
	const (
		clusterName  = "testcluster.example.com"
		project      = "test-project"
		zone         = "us-central1-a"
		instanceName = "nodes-1"
		migName      = "nodes-mig"
		templateName = "nodes-tmpl"
		igName       = "nodes"
	)

	var instanceGetCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	handler := newStandardGCEHandler(clusterName, project, zone, instanceName, migName, templateName, igName, func(r *http.Request) {
		instanceGetCalls.Add(1)
		once.Do(func() { close(started) })
		<-release
	})
	svc, cleanup := newFakeGCEService(t, handler)
	defer cleanup()

	id := &nodeIdentifier{
		computeService:  svc,
		project:         project,
		clusterName:     clusterName,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        defaultCacheTTL,
		maxCacheEntries: defaultMaxCacheEntries,
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: instanceName},
		Spec:       corev1.NodeSpec{ProviderID: fmt.Sprintf("gce://%s/%s/%s", project, zone, instanceName)},
	}

	const goroutines = 10
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := id.IdentifyNode(context.Background(), node)
			if err != nil {
				errs <- err
				return
			}
			if info.Labels[kops.NodeLabelInstanceGroup] != igName {
				errs <- fmt.Errorf("instance group label = %q, want %q", info.Labels[kops.NodeLabelInstanceGroup], igName)
				return
			}
			if _, ok := info.Labels[nodelabels.RoleLabelNode16]; !ok {
				errs <- fmt.Errorf("missing node role label: %v", info.Labels)
				return
			}
			// Mutate returned map to verify isolation across concurrent callers and cached state.
			info.Labels["mutated"] = "bad"
			delete(info.Labels, kops.NodeLabelInstanceGroup)
		}()
	}

	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent IdentifyNode() error: %v", err)
	}
	if got := instanceGetCalls.Load(); got != 1 {
		t.Fatalf("Instances.Get calls = %d, want 1 (singleflight coalescing)", got)
	}

	// Subsequent call must be served from cache with unmutated labels.
	cached, err := id.IdentifyNode(context.Background(), node)
	if err != nil {
		t.Fatalf("cached IdentifyNode() error = %v", err)
	}
	if got := instanceGetCalls.Load(); got != 1 {
		t.Fatalf("Instances.Get calls after cache hit = %d, want 1", got)
	}
	if cached.Labels[kops.NodeLabelInstanceGroup] != igName {
		t.Fatalf("cached instance group label = %q, want %q", cached.Labels[kops.NodeLabelInstanceGroup], igName)
	}
	if _, mutated := cached.Labels["mutated"]; mutated {
		t.Fatalf("cached labels leaked caller mutation: %v", cached.Labels)
	}
}
