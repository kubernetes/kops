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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

func TestPodLogStreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var active, lists atomic.Int32
	allStarted := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/pods":
			lists.Add(1)
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"PodList","items":[
				{"metadata":{"namespace":"ns","name":"broken"},
				"spec":{"initContainers":[{"name":"init"}],"containers":[{"name":"main"},{"name":"empty"},{"name":"denied"},{"name":"waiting"}]},
				"status":{"phase":"Running","initContainerStatuses":[{"name":"init","restartCount":1}],"containerStatuses":[
				{"name":"main","state":{"waiting":{"reason":"CrashLoopBackOff"}},"restartCount":3},
				{"name":"empty","restartCount":0},{"name":"denied","restartCount":0},{"name":"waiting","restartCount":0}]}},
				{"metadata":{"namespace":"ns","name":"healthy"},"status":{"phase":"Running"}},
				{"metadata":{"namespace":"ns","name":"failed"},"status":{"phase":"Failed"}},
				{"metadata":{"namespace":"ns","name":"deleted"},"spec":{"containers":[{"name":"gone"}]},"status":{"phase":"Running","containerStatuses":[{"name":"gone","restartCount":0}]}},
				{"metadata":{"namespace":"ns","name":"recovered"},"spec":{"containers":[{"name":"ready"}]},"status":{"phase":"Running","containerStatuses":[{"name":"ready","ready":true,"restartCount":2}]}},
				{"metadata":{"namespace":"ns","name":"../unsafe"},"spec":{"containers":[{"name":"x"}]}}
			]}`)
		case "/api/v1/namespaces/ns/pods/recovered/log":
			if r.URL.Query().Get("previous") == "true" {
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/api/v1/namespaces/ns/pods/deleted/log":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v1/namespaces/ns/pods/broken/log":
			// Synchronize all 7 concurrent container requests for one pod to
			// prove per-container concurrency without timing assumptions.
			if active.Add(1) == 7 {
				close(allStarted)
			}
			select {
			case <-allStarted:
			case <-ctx.Done():
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			previous := r.URL.Query().Get("previous") == "true"
			switch name := r.URL.Query().Get("container"); name {
			case "main":
				if previous {
					w.Header().Set("Content-Length", "100")
					_, _ = io.WriteString(w, "crash")
				} else {
					_, _ = io.WriteString(w, "\x1b[31mfailed\x1b[m\x00\nAuthorization: Bearer sensitive\n")
				}
			case "init":
				_, _ = fmt.Fprintf(w, "init previous=%t", previous)
			case "empty":
				w.WriteHeader(http.StatusOK)
			case "waiting":
				w.WriteHeader(http.StatusBadRequest)
			case "denied":
				w.WriteHeader(http.StatusForbidden)
			default:
				t.Errorf("unexpected container %q", name)
			}
		default:
			t.Errorf("unexpected request: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	a, err := NewArtifacts(dir)
	if err != nil {
		t.Fatal(err)
	}

	cfg := &rest.Config{Host: server.URL}
	k, err := NewKubernetesDumper(ctx, cfg, "yaml", a)
	if err != nil {
		t.Fatal(err)
	}

	err = k.dumpLogs(ctx)
	if err == nil {
		t.Fatal("dumpLogs() = nil, want transport and RBAC errors")
	}
	for _, wantSubstr := range []string{"ns/broken/main.previous.log", "unexpected EOF", "denied.log"} {
		if !strings.Contains(err.Error(), wantSubstr) {
			t.Errorf("dumpLogs() err = %v, want substring %q", err, wantSubstr)
		}
	}
	for _, unwanted := range []string{"ready.previous.log", "waiting.log", "gone.log"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("dumpLogs() err unexpectedly included benign 400/404 %q: %v", unwanted, err)
		}
	}

	a.RecordError(err)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	if lists.Load() != 1 || active.Load() != 7 {
		t.Fatalf("lists=%d active=%d, want lists=1 active=7", lists.Load(), active.Load())
	}
	if cfg.QPS != 0 || cfg.Timeout != 0 {
		t.Fatalf("NewKubernetesDumper mutated caller rest.Config: %+v", cfg)
	}

	const subdir = "cluster-info/ns/broken/"
	wantFiles := map[string]string{
		"init.log":          "init previous=false",
		"init.previous.log": "init previous=true",
		"main.previous.log": "crash",
		"main.log":          "failed\nAuthorization: [REDACTED]\n",
	}
	for name, want := range wantFiles {
		checkNodeFile(t, dir, subdir+name, want)
	}
	if files, err := os.ReadDir(filepath.Join(dir, subdir)); err != nil || len(files) != len(wantFiles) {
		t.Fatalf("pod log dir entries = %v (err=%v), want %d files", files, err, len(wantFiles))
	}

	s := readSummary(t, dir)
	pods := s.Kubernetes.UnhealthyPods
	if len(pods) != 3 {
		t.Fatalf("len(UnhealthyPods) = %d, want 3: %+v", len(pods), pods)
	}
	if pods[0].Restarts != 4 || pods[0].Reason != "CrashLoopBackOff" || pods[0].LogDirectory != "cluster-info/ns/broken" {
		t.Errorf("pods[0] = %+v, want broken pod with 4 restarts and CrashLoopBackOff", pods[0])
	}
	if pods[1].Name != "failed" || pods[2].Restarts != 2 {
		t.Errorf("unexpected remaining unhealthy pods: %+v", pods[1:])
	}
}

func TestPodStreamTimeoutAndSeparateListTimeout(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if partial {
					_, _ = io.WriteString(w, "partial log\n")
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()

			a, dir := nodeArtifacts(t)
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()

			k, err := NewKubernetesDumper(ctx, &rest.Config{Host: server.URL}, "json", a)
			if err != nil {
				t.Fatal(err)
			}

			err = k.downloadLog(ctx, logRequest{namespace: "ns", pod: "pod", container: "app"})
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "ns/pod/app.log") {
				t.Fatalf("downloadLog() err = %v, want DeadlineExceeded with stream path", err)
			}

			rel := "cluster-info/ns/pod/app.log"
			if partial {
				checkNodeFile(t, dir, rel, "partial log\n")
			} else if _, err := os.Stat(filepath.Join(dir, rel)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("empty timed-out stream created %s: stat err = %v", rel, err)
			}
		})
	}

	// Verify streaming pod logs are not truncated by a short rest.Config.Timeout
	// intended for API discovery and list calls.
	t.Run("outlives list timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "chunk1\n")
			w.(http.Flusher).Flush()
			time.Sleep(150 * time.Millisecond)
			_, _ = io.WriteString(w, "chunk2\n")
		}))
		defer server.Close()

		a, dir := nodeArtifacts(t)
		cfg := &rest.Config{Host: server.URL, Timeout: 50 * time.Millisecond}
		k, err := NewKubernetesDumper(t.Context(), cfg, "json", a)
		if err != nil {
			t.Fatal(err)
		}
		if err := k.downloadLog(t.Context(), logRequest{namespace: "ns", pod: "pod", container: "app"}); err != nil {
			t.Fatalf("downloadLog() cut off by list HTTP timeout: %v", err)
		}
		checkNodeFile(t, dir, "cluster-info/ns/pod/app.log", "chunk1\nchunk2\n")
	})
}
