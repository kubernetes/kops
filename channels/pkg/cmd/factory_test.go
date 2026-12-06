/*
Copyright The Kubernetes Authors.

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

package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestChannelsFactoryRESTConfigAndMapper(t *testing.T) {
	var includeWidget atomic.Bool
	var mu sync.Mutex
	var userAgents []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		userAgents = append(userAgents, r.Header.Get("User-Agent"))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_ = json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
		case "/api/v1":
			_ = json.NewEncoder(w).Encode(&metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: metav1.Verbs{"get", "list"}},
				},
			})
		case "/apis":
			groups := []metav1.APIGroup{}
			if includeWidget.Load() {
				groups = append(groups, metav1.APIGroup{
					Name:             "example.com",
					Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "example.com/v1", Version: "v1"}},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "example.com/v1", Version: "v1"},
				})
			}
			_ = json.NewEncoder(w).Encode(&metav1.APIGroupList{Groups: groups})
		case "/apis/example.com/v1":
			if !includeWidget.Load() {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(&metav1.APIResourceList{
				GroupVersion: "example.com/v1",
				APIResources: []metav1.APIResource{
					{Name: "widgets", Namespaced: true, Kind: "Widget", Verbs: metav1.Verbs{"get", "list"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	kubeconfigPath := filepath.Join(tmpDir, "kubeconfig")
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`, srv.URL)
	if err := os.WriteFile(kubeconfigPath, []byte(kubeconfig), 0o600); err != nil {
		t.Fatalf("writing kubeconfig: %v", err)
	}

	t.Setenv("KUBECONFIG", kubeconfigPath)
	t.Setenv("HOME", tmpDir)

	f := NewChannelsFactory()
	restConfig, err := f.RESTConfig()
	if err != nil {
		t.Fatalf("RESTConfig() error: %v", err)
	}
	if restConfig.Host != srv.URL {
		t.Errorf("Host = %q, want %q", restConfig.Host, srv.URL)
	}
	if restConfig.UserAgent != "kops" {
		t.Errorf("UserAgent = %q, want %q", restConfig.UserAgent, "kops")
	}
	if restConfig.Burst != 50 || restConfig.QPS != 20 {
		t.Errorf("Burst/QPS = %d/%v, want 50/20", restConfig.Burst, restConfig.QPS)
	}

	mapper, err := f.RESTMapper()
	if err != nil {
		t.Fatalf("RESTMapper() error: %v", err)
	}
	mapping, err := mapper.RESTMapping(schema.GroupKind{Kind: "ConfigMap"}, "v1")
	if err != nil {
		t.Fatalf("RESTMapping(ConfigMap) error: %v", err)
	}
	if mapping.Resource.Resource != "configmaps" {
		t.Errorf("Resource = %q, want %q", mapping.Resource.Resource, "configmaps")
	}

	widgetGK := schema.GroupKind{Group: "example.com", Kind: "Widget"}
	if _, err := mapper.RESTMapping(widgetGK, "v1"); !meta.IsNoMatchError(err) {
		t.Fatalf("expected NoMatchError for Widget before CRD exists, got: %v", err)
	}

	mu.Lock()
	if len(userAgents) == 0 {
		t.Error("expected discovery requests to hit test server")
	}
	for _, ua := range userAgents {
		if ua != "kops" {
			t.Errorf("discovery User-Agent = %q, want %q", ua, "kops")
		}
	}
	mu.Unlock()

	// A new factory starts with a fresh in-memory discovery cache and picks up new CRDs.
	includeWidget.Store(true)
	freshMapper, err := NewChannelsFactory().RESTMapper()
	if err != nil {
		t.Fatalf("fresh RESTMapper() error: %v", err)
	}
	widgetMapping, err := freshMapper.RESTMapping(widgetGK, "v1")
	if err != nil {
		t.Fatalf("fresh RESTMapping(Widget) error: %v", err)
	}
	if widgetMapping.Resource.Resource != "widgets" {
		t.Errorf("Resource = %q, want %q", widgetMapping.Resource.Resource, "widgets")
	}
}

func TestChannelsFactoryRESTConfigMissing(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("KUBECONFIG", filepath.Join(tmpDir, "missing"))
	t.Setenv("HOME", tmpDir)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")

	f := NewChannelsFactory()
	if _, err := f.RESTConfig(); err == nil {
		t.Fatal("expected RESTConfig() to fail when no kubeconfig or in-cluster config exists")
	}
	if _, err := f.RESTMapper(); err == nil {
		t.Fatal("expected RESTMapper() to fail when no kubeconfig or in-cluster config exists")
	}
}
