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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

func resourceResponse(s string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, s)
	}
}

func resourceServer(t *testing.T, output string, mux *http.ServeMux) (*KubernetesDumper, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mux.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	artifacts, err := NewArtifacts(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := artifacts.Close(); err != nil {
			t.Error(err)
		}
	})

	k, err := NewKubernetesDumper(t.Context(), &rest.Config{Host: server.URL, Timeout: 5 * time.Second}, output, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	return k, filepath.Join(dir, "cluster-info")
}

func coreDiscovery(resources string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api", resourceResponse(`{"versions":["v1"]}`))
	mux.HandleFunc("/apis", resourceResponse(`{"groups":[]}`))
	mux.HandleFunc("/api/v1", resourceResponse(`{"groupVersion":"v1","resources":[`+resources+`]}`))
	return mux
}

func readResource(t *testing.T, dir, file string, into any) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	if strings.HasSuffix(file, ".json") {
		err = json.Unmarshal(data, into)
	} else {
		err = yaml.Unmarshal(data, into)
	}
	if err != nil {
		t.Fatalf("decoding %s: %v\n%s", file, err, data)
	}
	return string(data)
}

func TestDumpResourcesRedactionAndTypes(t *testing.T) {
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			mux := coreDiscovery(`{"name":"secrets","namespaced":true,"verbs":["list"]},
				{"name":"events","namespaced":true,"verbs":["list"]},
				{"name":"services","namespaced":true,"verbs":["list"]}`)
			mux.HandleFunc("/api/v1/secrets", resourceResponse(`{"apiVersion":"v1","kind":"SecretList","items":[
				{"metadata":{"namespace":"a","name":"key","managedFields":[{}],"annotations":{
					"kubectl.kubernetes.io/last-applied-configuration":"leak1",
					"custom":"leak2",
					"kubernetes.io/service-account.name":"default-sa"
				}},
				"data":{"tls.key":"leak3"},"stringData":{"token":"leak4"}},
				{"metadata":{"namespace":"b","name":"other"},"data":{"secret":"leak5"}}]}`))
			mux.HandleFunc("/api/v1/events", resourceResponse(`{"apiVersion":"v1","kind":"EventList","items":[]}`))
			mux.HandleFunc("/api/v1/services", resourceResponse(`{"apiVersion":"v1","kind":"ServiceList","items":[
				{"metadata":{"namespace":"b","managedFields":[{}]},"text":"yes","number":"0123","id":9007199254740993,"weight":1.25}]}`))

			k, dir := resourceServer(t, format, mux)
			if err := k.dumpResources(t.Context()); err != nil {
				t.Fatalf("dumpResources() unexpected error: %v", err)
			}

			for _, ns := range []string{"a", "b"} {
				var secrets v1.SecretList
				body := readResource(t, dir, ns+"/secrets."+format, &secrets)
				if strings.Contains(body, "leak") || strings.Contains(body, "managedFields") || !strings.Contains(body, "REDACTED") {
					t.Errorf("SecretList(%s) redaction failed:\n%s", ns, body)
				}
				if len(secrets.Items) != 1 || secrets.Items[0].Namespace != ns {
					t.Errorf("SecretList(%s) items = %+v, want 1 item in namespace %s", ns, secrets.Items, ns)
				}
				if ns == "a" {
					ann := secrets.Items[0].Annotations
					if ann["kubernetes.io/service-account.name"] != "default-sa" {
						t.Errorf("service-account.name annotation = %q, want default-sa", ann["kubernetes.io/service-account.name"])
					}
					if ann["kubectl.kubernetes.io/last-applied-configuration"] != "REDACTED" || ann["custom"] != "REDACTED" {
						t.Errorf("Secret annotations = %v, want sensitive values REDACTED", ann)
					}
				}
				if _, err := os.Stat(filepath.Join(dir, ns, "events."+format)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("empty event list wrote file in %s: stat err = %v", ns, err)
				}
			}

			var services struct {
				Items []struct {
					Text   string
					Number string
					ID     int64
					Weight float64
				}
			}
			body := readResource(t, dir, "b/services."+format, &services)
			if len(services.Items) != 1 ||
				services.Items[0].Number != "0123" ||
				services.Items[0].Text != "yes" ||
				services.Items[0].ID != 9007199254740993 ||
				services.Items[0].Weight != 1.25 ||
				strings.Contains(body, "managedFields") {
				t.Errorf("unexpected scalar types or metadata:\n%s", body)
			}
		})
	}
}

func TestDumpResourcesHTTPFailures(t *testing.T) {
	mux := coreDiscovery(`{"name":"forbidden","verbs":["list"]},
		{"name":"broken","verbs":["list"]},
		{"name":"throttled","verbs":["list"]},
		{"name":"longwait","verbs":["list"]},
		{"name":"recovered","verbs":["list"]}`)
	mux.HandleFunc("/api/v1/forbidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("/api/v1/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	var throttled, longWait, recovered atomic.Int32
	mux.HandleFunc("/api/v1/throttled", func(w http.ResponseWriter, _ *http.Request) {
		throttled.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	mux.HandleFunc("/api/v1/longwait", func(w http.ResponseWriter, _ *http.Request) {
		longWait.Add(1)
		// Retry-After exceeding maxRetryAfterDelay must fail immediately without retrying.
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	mux.HandleFunc("/api/v1/recovered", func(w http.ResponseWriter, _ *http.Request) {
		if recovered.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"RecoveredList","items":[{"metadata":{"name":"found"}}]}`)
	})

	k, dir := resourceServer(t, "json", mux)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := k.dumpResources(ctx)
	if err == nil || ctx.Err() != nil {
		t.Fatalf("dumpResources() = %v (ctx=%v), want collection errors without timeout", err, ctx.Err())
	}
	for _, resource := range []string{"forbidden", "broken", "throttled", "longwait"} {
		if !strings.Contains(err.Error(), resource) {
			t.Errorf("missing error for %s: %v", resource, err)
		}
		if _, err := os.Stat(filepath.Join(dir, resource+".json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected artifact for failed %s list: stat err = %v", resource, err)
		}
	}
	if got := throttled.Load(); got != maxRateLimitRetries+1 {
		t.Errorf("throttled attempts = %d, want %d", got, maxRateLimitRetries+1)
	}
	if got := longWait.Load(); got != 1 {
		t.Errorf("longwait attempts = %d, want 1 (no early retry)", got)
	}
	if got := recovered.Load(); got != 2 {
		t.Errorf("recovered attempts = %d, want 2", got)
	}

	var list unstructured.UnstructuredList
	readResource(t, dir, "recovered.json", &list)
	if len(list.Items) != 1 || list.Items[0].GetName() != "found" {
		t.Errorf("recovered items = %v, want [found]", list.Items)
	}
}

func TestDumpResourcesNamespaceFallback(t *testing.T) {
	mux := coreDiscovery(`{"name":"namespaces","verbs":["list"]},{"name":"pods","namespaced":true,"verbs":["list"]}`)
	var requests atomic.Int32
	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"NamespaceList","items":[{"metadata":{"name":"denied"}},{"metadata":{"name":"allowed"}}]}`)
	})
	forbidden := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
	mux.HandleFunc("/api/v1/pods", forbidden)
	mux.HandleFunc("/api/v1/namespaces/denied/pods", forbidden)
	mux.HandleFunc("/api/v1/namespaces/allowed/pods", resourceResponse(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"namespace":"allowed","name":"found"}}]}`))

	k, dir := resourceServer(t, "json", mux)
	k.pods = func() (*v1.PodList, error) { return nil, errors.New("no snapshot") }

	err := k.dumpResources(t.Context())
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("dumpResources() err = %v, want denied namespace error", err)
	}

	var namespaces v1.NamespaceList
	readResource(t, dir, "namespaces.json", &namespaces)
	if requests.Load() != 1 || len(namespaces.Items) != 2 {
		t.Errorf("namespaces = %d from %d requests, want 2 from 1", len(namespaces.Items), requests.Load())
	}

	var pods v1.PodList
	readResource(t, dir, "allowed/pods.json", &pods)
	if len(pods.Items) != 1 || pods.Items[0].Name != "found" {
		t.Errorf("allowed pods = %+v, want [found]", pods.Items)
	}
}

func TestDumpResourcesPartialDiscovery(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api", resourceResponse(`{"versions":["v1"]}`))
	mux.HandleFunc("/api/v1", resourceResponse(`{"groupVersion":"v1","resources":[]}`))
	mux.HandleFunc("/apis", resourceResponse(`{"groups":[{"name":"demo.example",
		"versions":[{"version":"v1beta1"},{"version":"v1"},{"version":"v2"}],
		"preferredVersion":{"version":"v1"}}]}`))
	mux.HandleFunc("/apis/demo.example/v2", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/apis/demo.example/v1beta1", resourceResponse(`{"groupVersion":"demo.example/v1beta1","resources":[
		{"name":"widgets","verbs":["list"]},{"name":"legacy","verbs":["list"]}]}`))
	mux.HandleFunc("/apis/demo.example/v1", resourceResponse(`{"groupVersion":"demo.example/v1","resources":[
		{"name":"widgets","verbs":["list"]},{"name":"widgets/status","verbs":["list"]},{"name":"legacy","verbs":["get"]}]}`))
	mux.HandleFunc("/apis/demo.example/v1beta1/widgets", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("listed duplicate non-preferred widgets")
		w.WriteHeader(http.StatusNotFound)
	})
	for name, version := range map[string]string{"legacy": "v1beta1", "widgets": "v1"} {
		mux.HandleFunc(
			"/apis/demo.example/"+version+"/"+name,
			resourceResponse(fmt.Sprintf(`{"apiVersion":"demo.example/%s","kind":"List","items":[{"kind":"Widget","apiVersion":"demo.example/%s","metadata":{"name":%q}}]}`, version, version, name)),
		)
	}

	k, dir := resourceServer(t, "json", mux)
	err := k.dumpResources(t.Context())
	if err == nil || !strings.Contains(err.Error(), "demo.example/v2") || strings.Contains(err.Error(), "widgets") {
		t.Errorf("dumpResources() err = %v, want only demo.example/v2 discovery error", err)
	}
	for name, version := range map[string]string{"legacy": "v1beta1", "widgets": "v1"} {
		var list unstructured.UnstructuredList
		readResource(t, dir, name+".demo.example.json", &list)
		if len(list.Items) != 1 || list.Items[0].GetName() != name || list.GetAPIVersion() != "demo.example/"+version {
			t.Errorf("resource %s = %+v, want apiVersion demo.example/%s", name, list, version)
		}
	}
}

func TestDumpResourcesAggregatedDiscovery(t *testing.T) {
	mux := http.NewServeMux()
	aggregate := func(items string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", discovery.AcceptV2)
			_, _ = fmt.Fprintf(w, `{"apiVersion":"apidiscovery.k8s.io/v2","kind":"APIGroupDiscoveryList","items":[%s]}`, items)
		}
	}
	mux.HandleFunc("/api", aggregate(`{"metadata":{"name":""},"versions":[{"version":"v1","freshness":"Current","resources":[
		{"resource":"services","scope":"Namespaced","verbs":["list"],"responseKind":{"version":"v1","kind":"Service"}}]}]}`))
	mux.HandleFunc("/apis", aggregate(`{"metadata":{"name":"broken.example"},"versions":[{"version":"v1","freshness":"Stale"}]}`))
	mux.HandleFunc("/api/v1/services", resourceResponse(`{"apiVersion":"v1","kind":"ServiceList","items":[
		{"metadata":{"namespace":"../outside","name":"unsafe"}},{"metadata":{"namespace":"default","name":"kept"}}]}`))

	k, dir := resourceServer(t, "json", mux)
	err := k.dumpResources(t.Context())
	if err == nil || !strings.Contains(err.Error(), "broken.example") || !strings.Contains(err.Error(), "outside") {
		t.Errorf("dumpResources() err = %v, want stale discovery and unsafe namespace errors", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "outside")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unsafe namespace escaped cluster-info: stat err = %v", err)
	}
	var services v1.ServiceList
	readResource(t, dir, "default/services.json", &services)
	if len(services.Items) != 1 || services.Items[0].Name != "kept" {
		t.Errorf("services = %+v, want [kept]", services.Items)
	}
}

func TestDumpResourcesSnapshots(t *testing.T) {
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			mux := coreDiscovery(`{"name":"nodes","verbs":["list"]},{"name":"pods","verbs":["list"],"namespaced":true}`)
			mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected API list request: %s", r.URL)
				w.WriteHeader(http.StatusNotFound)
			})

			k, dir := resourceServer(t, format, mux)
			meta := metav1.ObjectMeta{
				Name:          "worker",
				ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "controller"}},
			}
			nodes := &v1.NodeList{Items: []v1.Node{{ObjectMeta: meta}}}
			meta.Namespace = "system"
			pods := &v1.PodList{Items: []v1.Pod{{ObjectMeta: meta, Spec: v1.PodSpec{NodeName: "worker"}}}}
			k.nodes = func() (*v1.NodeList, error) { return nodes, nil }
			k.pods = func() (*v1.PodList, error) { return pods, nil }

			if err := k.dumpResources(t.Context()); err != nil {
				t.Fatalf("dumpResources() unexpected error: %v", err)
			}

			var gotNodes v1.NodeList
			readResource(t, dir, "nodes."+format, &gotNodes)
			if gotNodes.Kind != "NodeList" || len(gotNodes.Items) != 1 || gotNodes.Items[0].Name != "worker" || gotNodes.Items[0].ManagedFields != nil {
				t.Errorf("gotNodes = %+v", gotNodes)
			}

			var gotPods v1.PodList
			readResource(t, dir, "system/pods."+format, &gotPods)
			if gotPods.Kind != "PodList" || len(gotPods.Items) != 1 || gotPods.Items[0].Kind != "Pod" || gotPods.Items[0].Spec.NodeName != "worker" || gotPods.Items[0].ManagedFields != nil {
				t.Errorf("gotPods = %+v", gotPods)
			}
			if nodes.Items[0].Kind != "" || nodes.Items[0].ManagedFields == nil || pods.Items[0].Kind != "" || pods.Items[0].ManagedFields == nil {
				t.Error("shared snapshots were mutated")
			}
		})
	}
}

func TestDumpResourcesCancellation(t *testing.T) {
	for _, stage := range []string{"discovery", "retry"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			mux := http.NewServeMux()
			if stage == "discovery" {
				mux.HandleFunc("/api", func(_ http.ResponseWriter, r *http.Request) {
					cancel()
					<-r.Context().Done()
				})
			} else {
				mux = coreDiscovery(`{"name":"events","verbs":["list"]}`)
				mux.HandleFunc("/api/v1/events", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Retry-After", "5")
					w.WriteHeader(http.StatusTooManyRequests)
					cancel()
				})
			}

			k, _ := resourceServer(t, "json", mux)
			start := time.Now()
			if err := k.dumpResources(ctx); !errors.Is(err, context.Canceled) || time.Since(start) >= 3*time.Second {
				t.Fatalf("dumpResources(%s) = %v after %v, want prompt cancellation", stage, err, time.Since(start))
			}
		})
	}
}

func TestParallelZeroWorkersDoesNotDeadlock(t *testing.T) {
	var ran atomic.Int64
	err := parallel(t.Context(), 0, slices.Values([]int{1, 2, 3}), func(v int) error {
		ran.Add(int64(v))
		return nil
	})
	if err != nil {
		t.Fatalf("parallel() unexpected error: %v", err)
	}
	if got := ran.Load(); got != 6 {
		t.Fatalf("parallel() sum = %d, want 6", got)
	}
}

func BenchmarkResourceEncoding(b *testing.B) {
	list := &unstructured.UnstructuredList{
		Object: map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "DeploymentList",
		},
	}
	for i := range 50 {
		list.Items = append(list.Items, unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":      fmt.Sprintf("api-%d", i),
					"namespace": "system",
					"labels":    map[string]any{"app": "api"},
				},
				"spec": map[string]any{
					"replicas": int64(3),
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{
								map[string]any{"name": "api", "image": "example.com/api:v1"},
							},
						},
					},
				},
			},
		})
	}
	native := list.UnstructuredContent()

	for _, format := range []string{"json", "yaml"} {
		b.Run(format+"/legacy", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				data, err := list.MarshalJSON()
				if err != nil {
					b.Fatal(err)
				}
				if format == "yaml" {
					data, err = yaml.JSONToYAML(data)
					if err != nil {
						b.Fatal(err)
					}
				}
				_, _ = io.Discard.Write(data)
			}
		})
		b.Run(format+"/native", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := encodeResourceList(io.Discard, format, native); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
