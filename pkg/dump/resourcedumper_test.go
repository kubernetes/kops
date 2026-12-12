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

package dump

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	yamlv3 "go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

func TestResourceDumperHandles4xx5xxRedactionAndEmptyLists(t *testing.T) {
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	secretDataVal := base64.StdEncoding.EncodeToString([]byte("super-secret-data"))
	secretStringVal := "super-secret-stringdata"
	secretLastAppliedVal := base64.StdEncoding.EncodeToString([]byte("super-secret-last-applied"))

	routes := map[string]struct {
		code int
		body []byte
	}{
		"/api":  {200, mustJSON(metav1.APIVersions{Versions: []string{"v1"}})},
		"/apis": {200, mustJSON(metav1.APIGroupList{})},
		"/api/v1": {200, mustJSON(metav1.APIResourceList{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "secrets", Namespaced: true, Kind: "Secret", Verbs: []string{"list"}},
				{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: []string{"list"}},
				{Name: "forbiddenitems", Namespaced: false, Kind: "ForbiddenItem", Verbs: []string{"list"}},
				{Name: "erroritems", Namespaced: false, Kind: "ErrorItem", Verbs: []string{"list"}},
			},
		})},
		"/api/v1/namespaces": {200, mustJSON(corev1.NamespaceList{
			Items: []corev1.Namespace{{ObjectMeta: metav1.ObjectMeta{Name: "default"}}},
		})},
		"/api/v1/namespaces/default/secrets": {200, mustJSON(map[string]any{
			"apiVersion": "v1",
			"kind":       "SecretList",
			"items": []map[string]any{{
				"apiVersion": "v1",
				"kind":       "Secret",
				"metadata": map[string]any{
					"name":      "my-secret",
					"namespace": "default",
					"managedFields": []map[string]any{
						{"manager": "kubectl"},
					},
					"annotations": map[string]any{
						"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"k":"` + secretLastAppliedVal + `"}}`,
						"safe-annotation": "keep-me",
					},
				},
				"data":       map[string]any{"k": secretDataVal},
				"stringData": map[string]any{"p": secretStringVal},
			}},
		})},
		"/api/v1/namespaces/default/configmaps": {200, mustJSON(map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMapList",
			"items":      []any{},
		})},
		"/api/v1/forbiddenitems": {403, mustJSON(metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   "Failure",
			Reason:   metav1.StatusReasonForbidden,
			Code:     403,
		})},
		"/api/v1/erroritems": {500, mustJSON(metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   "Failure",
			Reason:   metav1.StatusReasonInternalError,
			Code:     500,
		})},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if resp, ok := routes[r.URL.Path]; ok {
			w.WriteHeader(resp.code)
			_, _ = w.Write(resp.body)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()

	dir := t.TempDir()
	rd, err := NewResourceDumper(&rest.Config{Host: srv.URL}, "yaml", dir)
	if err != nil {
		t.Fatalf("NewResourceDumper: %v", err)
	}

	// Must complete without deadlocking on 403 and must propagate the 500 error.
	dumpErr := rd.DumpResources(t.Context())
	if dumpErr == nil || !strings.Contains(dumpErr.Error(), "erroritems") {
		t.Fatalf("DumpResources() err = %v, want error mentioning erroritems", dumpErr)
	}

	// Empty configmaps list must NOT produce a clutter file.
	if _, err := os.Stat(filepath.Join(dir, "cluster-info", "default", "configmaps.yaml")); !os.IsNotExist(err) {
		t.Errorf("empty configmaps list should not be written; stat err = %v", err)
	}

	// Secret must be valid YAML with managedFields stripped and all secret fields redacted.
	secretBytes, err := os.ReadFile(filepath.Join(dir, "cluster-info", "default", "secrets.yaml"))
	if err != nil {
		t.Fatalf("reading secrets.yaml: %v", err)
	}
	secretStr := string(secretBytes)
	for _, leaked := range []string{secretDataVal, secretStringVal, secretLastAppliedVal, "managedFields"} {
		if strings.Contains(secretStr, leaked) {
			t.Errorf("secrets.yaml still contains %q:\n%s", leaked, secretStr)
		}
	}
	if !strings.Contains(secretStr, "keep-me") {
		t.Errorf("non-sensitive annotation was unexpectedly stripped:\n%s", secretStr)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(secretBytes, &parsed); err != nil {
		t.Fatalf("secrets.yaml is not valid YAML: %v", err)
	}

	// Summary file must record namespaces, resource files, and error.
	summaryBytes, err := os.ReadFile(filepath.Join(dir, DumpSummaryFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", DumpSummaryFileName, err)
	}
	var summary DumpSummary
	if err := json.Unmarshal(summaryBytes, &summary); err != nil {
		t.Fatalf("unmarshaling %s: %v", DumpSummaryFileName, err)
	}
	if summary.Kubernetes == nil || summary.Kubernetes.Namespaces != 1 || summary.Kubernetes.ResourceFiles != 1 {
		t.Errorf("unexpected kubernetes summary: %+v", summary.Kubernetes)
	}
	if len(summary.Errors) == 0 {
		t.Errorf("expected error recorded in summary")
	}
}

func TestIsEmptyListJSON(t *testing.T) {
	grid := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "empty", raw: "", want: true},
		{name: "compact empty items", raw: `{"apiVersion":"v1","kind":"PodList","items":[]}`, want: true},
		{name: "spaced empty items", raw: `{"apiVersion":"v1", "items" : [ ] }`, want: true},
		{name: "null items", raw: `{"apiVersion":"v1","items":null}`, want: true},
		{name: "non-empty items", raw: `{"apiVersion":"v1","items":[{"metadata":{"name":"a"}}]}`, want: false},
		{name: "nested items:[] inside non-empty item payload must not false-positive", raw: `{"apiVersion":"v1","items":[{"data":{"note":"\"items\":[]"}}]}`, want: false},
		{name: "nested object with items:[] field before top-level non-empty items", raw: `{"metadata":{"extra":{"items":[]}},"items":[{"metadata":{"name":"a"}}]}`, want: false},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			if got := isEmptyListJSON([]byte(g.raw)); got != g.want {
				t.Errorf("isEmptyListJSON(%s) = %v, want %v", g.raw, got, g.want)
			}
		})
	}
}

func TestResourceDumperNonPreferredVersions429AndYAMLHardCases(t *testing.T) {
	var retryHits atomic.Int32
	var permanent429Hits atomic.Int32

	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, `{"versions":["v1"]}`) })
	mux.HandleFunc("/api/v1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"groupVersion":"v1","resources":[
			{"name":"configmaps","namespaced":true,"verbs":["list"]},
			{"name":"nodes","namespaced":false,"verbs":["list"]},
			{"name":"persistentvolumes","namespaced":false,"verbs":["list"]}
		]}`)
	})
	mux.HandleFunc("/apis", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"groups":[{"name":"example.io","versions":[
			{"groupVersion":"example.io/v1","version":"v1"},
			{"groupVersion":"example.io/v1alpha1","version":"v1alpha1"}
		],"preferredVersion":{"groupVersion":"example.io/v1","version":"v1"}}]}`)
	})
	mux.HandleFunc("/apis/example.io/v1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"groupVersion":"example.io/v1","resources":[{"name":"widgets","namespaced":false,"verbs":["list"]}]}`)
	})
	mux.HandleFunc("/apis/example.io/v1alpha1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"groupVersion":"example.io/v1alpha1","resources":[
			{"name":"widgets","namespaced":false,"verbs":["list"]},
			{"name":"gadgets","namespaced":false,"verbs":["list"]}
		]}`)
	})
	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"apiVersion":"v1","kind":"NamespaceList","items":[{"metadata":{"name":"default"}}]}`)
	})
	mux.HandleFunc("/apis/example.io/v1/widgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"apiVersion":"example.io/v1","kind":"WidgetList","items":[{"metadata":{"name":"preferred-widget"}}]}`)
	})
	mux.HandleFunc("/apis/example.io/v1alpha1/widgets", func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("should not fetch non-preferred version of resource already in preferred version")
		w.WriteHeader(500)
	})
	mux.HandleFunc("/apis/example.io/v1alpha1/gadgets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"apiVersion":"example.io/v1alpha1","kind":"GadgetList","items":[{"metadata":{"name":"alpha-only-gadget"}}]}`)
	})
	// Transient 429 on persistentvolumes succeeds on retry 2.
	mux.HandleFunc("/api/v1/persistentvolumes", func(w http.ResponseWriter, _ *http.Request) {
		if retryHits.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		writeJSON(w, `{"apiVersion":"v1","kind":"PersistentVolumeList","items":[{"metadata":{"name":"pv-after-retry"}}]}`)
	})
	// Persistent 429 on nodes must return an error, never be silently skipped.
	mux.HandleFunc("/api/v1/nodes", func(w http.ResponseWriter, _ *http.Request) {
		permanent429Hits.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	// ConfigMap with hard YAML edge cases: tab-first multiline, C1 control, NEL, LS, U+FFFE, huge int.
	cmPayload, _ := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMapList",
		"items": []map[string]any{{
			"metadata": map[string]any{"name": "tricky"},
			"data": map[string]any{
				"tabFirst": "\tfoo\nbar\n",
				"c1Ctrl":   "it\u0092s\nbroken\n",
				"nel":      "a\u0085b\nc\n",
				"ls":       "a\u2028b\nc\n",
				"fffe":     "a\ufffeb",
				"del":      "a\x7fb",
				"a\x7fb":   "key-with-del",
				"bom":      "\ufeffabc",
				"tilde":    "~",
				"no":       "NO",
			},
		}},
	})
	mux.HandleFunc("/api/v1/namespaces/default/configmaps", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cmPayload)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	// Seed a stale summary to verify ResetDumpSummary clears it.
	if err := os.WriteFile(filepath.Join(dir, DumpSummaryFileName), []byte(`{"schemaVersion":"v1","errors":["stale-error"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetDumpSummary(dir)

	rd, err := NewResourceDumper(&rest.Config{Host: srv.URL}, "yaml", dir)
	if err != nil {
		t.Fatalf("NewResourceDumper: %v", err)
	}
	dumpErr := rd.DumpResources(t.Context())
	if dumpErr == nil || !strings.Contains(dumpErr.Error(), "nodes") || !strings.Contains(dumpErr.Error(), "429") {
		t.Fatalf("DumpResources() err = %v, want 429 error mentioning nodes", dumpErr)
	}
	if permanent429Hits.Load() != maxHTTPAttempts {
		t.Errorf("nodes 429 attempts = %d, want %d", permanent429Hits.Load(), maxHTTPAttempts)
	}
	if retryHits.Load() != 2 {
		t.Errorf("persistentvolumes retry attempts = %d, want 2", retryHits.Load())
	}

	// Verify preferred widget, alpha-only gadget, and retried PV were all dumped.
	for _, rel := range []string{
		"cluster-info/example.io.widgets.yaml",
		"cluster-info/example.io.gadgets.yaml",
		"cluster-info/persistentvolumes.yaml",
	} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("expected %s to exist: %v", rel, err)
		}
	}

	// Verify configmaps.yaml parses cleanly under BOTH sigs.k8s.io/yaml AND go.yaml.in/yaml/v3.
	cmBytes, err := os.ReadFile(filepath.Join(dir, "cluster-info/default/configmaps.yaml"))
	if err != nil {
		t.Fatalf("reading configmaps.yaml: %v", err)
	}
	var sigsParsed, v3Parsed map[string]any
	if err := yaml.Unmarshal(cmBytes, &sigsParsed); err != nil {
		t.Errorf("sigs.k8s.io/yaml failed to parse configmaps.yaml: %v\n%s", err, cmBytes)
	}
	if err := yamlv3.Unmarshal(cmBytes, &v3Parsed); err != nil {
		t.Errorf("go.yaml.in/yaml/v3 failed to parse configmaps.yaml: %v\n%s", err, cmBytes)
	}

	// Verify stale error was cleared and 429 error was recorded in summary.
	sumBytes, err := os.ReadFile(filepath.Join(dir, DumpSummaryFileName))
	if err != nil {
		t.Fatalf("reading summary: %v", err)
	}
	if strings.Contains(string(sumBytes), "stale-error") {
		t.Errorf("ResetDumpSummary did not clear stale summary error")
	}
	if !strings.Contains(string(sumBytes), "429") {
		t.Errorf("summary missing 429 error: %s", sumBytes)
	}
}

func TestResourceDumperSurfacesPartialDiscoveryFailure(t *testing.T) {
	mux := http.NewServeMux()
	j := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) { j(w, `{"versions":["v1"]}`) })
	mux.HandleFunc("/api/v1", func(w http.ResponseWriter, _ *http.Request) {
		j(w, `{"groupVersion":"v1","resources":[{"name":"nodes","namespaced":false,"verbs":["list"]}]}`)
	})
	mux.HandleFunc("/apis", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, _ *http.Request) {
		j(w, `{"apiVersion":"v1","kind":"NamespaceList","items":[{"metadata":{"name":"default"}}]}`)
	})
	mux.HandleFunc("/api/v1/nodes", func(w http.ResponseWriter, _ *http.Request) {
		j(w, `{"apiVersion":"v1","kind":"NodeList","items":[{"metadata":{"name":"n1"}}]}`)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	rd, err := NewResourceDumper(&rest.Config{Host: srv.URL}, "yaml", dir)
	if err != nil {
		t.Fatal(err)
	}
	err = rd.DumpResources(t.Context())
	if err == nil || !strings.Contains(err.Error(), "/apis") {
		t.Fatalf("DumpResources() err = %v, want /apis discovery error", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "cluster-info/nodes.yaml")); statErr != nil {
		t.Errorf("expected core /api/v1 nodes.yaml to still be dumped: %v", statErr)
	}
	sumBytes, err := os.ReadFile(filepath.Join(dir, DumpSummaryFileName))
	if err != nil || !strings.Contains(string(sumBytes), "/apis") {
		t.Errorf("expected /apis error in %s: %s (err=%v)", DumpSummaryFileName, sumBytes, err)
	}
}
