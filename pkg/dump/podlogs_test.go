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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestPodLogDumperStreamsSanitizesAndReportsTransportErrors(t *testing.T) {
	pods := corev1.PodList{
		Items: []corev1.Pod{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "healthy", Namespace: "default"},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "init"}},
					Containers:     []corev1.Container{{Name: "app"}},
				},
				Status: corev1.PodStatus{
					Phase:             corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "flaky", Namespace: "kube-system"},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app"}},
				},
				Status: corev1.PodStatus{
					Phase:             corev1.PodFailed,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: false, RestartCount: 4}},
				},
			},
		},
	}

	podsJSON, err := json.Marshal(pods)
	if err != nil {
		t.Fatal(err)
	}
	status400, err := json.Marshal(metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   "Failure",
		Code:     400,
		Reason:   metav1.StatusReasonBadRequest,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/pods":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(podsJSON)
		case "/api/v1/namespaces/default/pods/healthy/log":
			if r.URL.Query().Get("previous") == "true" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				_, _ = w.Write(status400)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			if r.URL.Query().Get("container") == "init" {
				_, _ = w.Write([]byte("init ok\n"))
				return
			}
			_, _ = w.Write([]byte("\x1b[32mrunning\x1b[0m\x00 Authorization: Bearer eyJhbGciOiJSUzI1NiJ9.SECRETTOKEN1234567890.SIG\n"))
		case "/api/v1/namespaces/kube-system/pods/flaky/log":
			if r.URL.Query().Get("previous") == "true" {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte("previous crash log\n"))
				return
			}
			// Simulate abrupt TCP reset on current logs.
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	pd, err := NewPodLogDumper(&rest.Config{Host: srv.URL}, dir)
	if err != nil {
		t.Fatalf("NewPodLogDumper: %v", err)
	}

	dumpErr := pd.DumpLogs(t.Context())
	if dumpErr == nil || !strings.Contains(dumpErr.Error(), "flaky") {
		t.Fatalf("DumpLogs() err = %v, want transport error mentioning flaky", dumpErr)
	}

	// Failed transport fetch must NOT create an empty file.
	if _, err := os.Stat(filepath.Join(dir, "cluster-info", "kube-system", "flaky", "app.log")); !os.IsNotExist(err) {
		t.Errorf("failed transport fetch created app.log; stat err = %v", err)
	}
	// Previous log of flaky pod must exist.
	prevBytes, err := os.ReadFile(filepath.Join(dir, "cluster-info", "kube-system", "flaky", "app.previous.log"))
	if err != nil || !strings.Contains(string(prevBytes), "previous crash log") {
		t.Errorf("expected flaky previous log, got %q (err=%v)", prevBytes, err)
	}

	// Healthy pod app log must be sanitized (no ANSI, no NUL, Bearer redacted).
	appBytes, err := os.ReadFile(filepath.Join(dir, "cluster-info", "default", "healthy", "app.log"))
	if err != nil {
		t.Fatalf("reading healthy app.log: %v", err)
	}
	appStr := string(appBytes)
	if strings.Contains(appStr, "\x1b") || strings.Contains(appStr, "\x00") || strings.Contains(appStr, "SECRETTOKEN1234567890") {
		t.Errorf("healthy app.log was not sanitized properly: %q", appStr)
	}
	if !strings.Contains(appStr, "running") || !strings.Contains(appStr, "Bearer [REDACTED]") {
		t.Errorf("healthy app.log missing expected content: %q", appStr)
	}

	// Summary must highlight the unhealthy pod.
	summaryBytes, err := os.ReadFile(filepath.Join(dir, DumpSummaryFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", DumpSummaryFileName, err)
	}
	var summary DumpSummary
	if err := json.Unmarshal(summaryBytes, &summary); err != nil {
		t.Fatalf("unmarshaling summary: %v", err)
	}
	if summary.Kubernetes == nil || summary.Kubernetes.TotalPods != 2 || len(summary.Kubernetes.UnhealthyPods) != 1 {
		t.Fatalf("unexpected kubernetes summary: %+v", summary.Kubernetes)
	}
	if summary.Kubernetes.UnhealthyPods[0].Name != "flaky" || summary.Kubernetes.UnhealthyPods[0].Restarts != 4 {
		t.Errorf("unexpected unhealthy pod summary: %+v", summary.Kubernetes.UnhealthyPods[0])
	}
}

func TestPodLogDumperPreservesPartialLogOnStreamTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/pods":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"slow","namespace":"default"},"spec":{"containers":[{"name":"app"}]},"status":{"phase":"Running"}}]}`))
		case "/api/v1/namespaces/default/pods/slow/log":
			if r.URL.Query().Get("previous") == "true" {
				w.WriteHeader(400)
				return
			}
			fl := w.(http.Flusher)
			for i := range 20 {
				_, _ = fmt.Fprintf(w, "slow line %d\n", i)
				fl.Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(80 * time.Millisecond):
				}
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	pd, err := NewPodLogDumper(&rest.Config{Host: srv.URL, Timeout: 300 * time.Millisecond}, dir)
	if err != nil {
		t.Fatalf("NewPodLogDumper: %v", err)
	}
	if err := pd.DumpLogs(t.Context()); err == nil {
		t.Fatalf("expected timeout error from DumpLogs, got nil")
	}
	got, err := os.ReadFile(filepath.Join(dir, "cluster-info", "default", "slow", "app.log"))
	if err != nil {
		t.Fatalf("expected partial app.log to be preserved on timeout, got err: %v", err)
	}
	if !strings.Contains(string(got), "slow line 0") {
		t.Errorf("partial app.log missing streamed lines: %q", got)
	}
}
