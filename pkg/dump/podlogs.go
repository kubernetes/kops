/*
Copyright 2023 The Kubernetes Authors.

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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

const (
	podLogDumpConcurrency = 16
	podLogCopyBufSize     = 4 * 1024
)

type podLogDumper struct {
	httpClient   *http.Client
	scheme       string
	host         string
	basePath     string
	artifactsDir string
	createdDirs  sync.Map
}

type containerLogJob struct {
	namespace   string
	podName     string
	container   string
	tryPrevious bool
}

type podLogWorkerState struct {
	copyBuf []byte
	bw      *bufio.Writer
	lf      lazySanitizedFile
}

// podListLite decodes only the fields needed for log collection and summary
// triage, avoiding decoding megabytes of unused volumes/env/managedFields on
// large multi-thousand-pod clusters.
type podListLite struct {
	Items []podLite `json:"items"`
}

type podLite struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		InitContainers      []containerNameLite `json:"initContainers"`
		Containers          []containerNameLite `json:"containers"`
		EphemeralContainers []containerNameLite `json:"ephemeralContainers"`
	} `json:"spec"`
	Status struct {
		Phase                 string                `json:"phase"`
		InitContainerStatuses []containerStatusLite `json:"initContainerStatuses"`
		ContainerStatuses     []containerStatusLite `json:"containerStatuses"`
	} `json:"status"`
}

type containerNameLite struct {
	Name string `json:"name"`
}

type containerStatusLite struct {
	Ready        bool  `json:"ready"`
	RestartCount int32 `json:"restartCount"`
}

func NewPodLogDumper(k8sConfig *rest.Config, artifactsDir string) (*podLogDumper, error) {
	cfg := rest.CopyConfig(k8sConfig)
	hostURL, _, err := rest.DefaultServerURL(cfg.Host, "", schema.GroupVersion{}, true)
	if err != nil {
		return nil, fmt.Errorf("parsing server URL %q: %w", cfg.Host, err)
	}
	httpClient, err := newK8sHTTPClient(cfg, podLogDumpConcurrency)
	if err != nil {
		return nil, fmt.Errorf("creating http client: %w", err)
	}
	return &podLogDumper{
		httpClient:   httpClient,
		scheme:       hostURL.Scheme,
		host:         hostURL.Host,
		basePath:     strings.TrimRight(hostURL.Path, "/"),
		artifactsDir: artifactsDir,
	}, nil
}

func (d *podLogDumper) newGETRequest(ctx context.Context, reqPath, rawQuery string, acceptJSON bool) *http.Request {
	var hdr http.Header
	if acceptJSON {
		hdr = http.Header{"Accept": acceptJSONHeader}
	}
	req := http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Scheme:   d.scheme,
			Host:     d.host,
			Path:     d.basePath + reqPath,
			RawQuery: rawQuery,
		},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     hdr,
		Host:       d.host,
	}
	return req.WithContext(ctx)
}

func (d *podLogDumper) listPods(ctx context.Context) (*podListLite, error) {
	resp, err := doWithRetry(ctx, d.httpClient, func() (*http.Request, error) {
		return d.newGETRequest(ctx, "/api/v1/pods", "", true), nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	var list podListLite
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	return &list, nil
}

func (d *podLogDumper) DumpLogs(ctx context.Context) error {
	klog.Info("Dumping k8s pod logs")
	defer d.httpClient.CloseIdleConnections()

	allPods, err := d.listPods(ctx)
	if err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}

	unhealthy := collectUnhealthyPods(allPods.Items)

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		dumpErr error
		errMsgs []string
	)

	// Schedule main containers before init/ephemeral containers (Longest-Processing-Time-First):
	// application containers typically produce much larger logs than short-lived init containers,
	// so starting them first avoids tail stragglers at the end of the worker pool.
	containerJobs := make([]containerLogJob, 0, len(allPods.Items)*2)
	for i := range allPods.Items {
		pod := &allPods.Items[i]
		for j := range pod.Spec.Containers {
			containerJobs = append(containerJobs, containerLogJob{
				namespace:   pod.Metadata.Namespace,
				podName:     pod.Metadata.Name,
				container:   pod.Spec.Containers[j].Name,
				tryPrevious: true,
			})
		}
	}
	for i := range allPods.Items {
		pod := &allPods.Items[i]
		for j := range pod.Spec.InitContainers {
			containerJobs = append(containerJobs, containerLogJob{
				namespace:   pod.Metadata.Namespace,
				podName:     pod.Metadata.Name,
				container:   pod.Spec.InitContainers[j].Name,
				tryPrevious: true,
			})
		}
		for j := range pod.Spec.EphemeralContainers {
			containerJobs = append(containerJobs, containerLogJob{
				namespace:   pod.Metadata.Namespace,
				podName:     pod.Metadata.Name,
				container:   pod.Spec.EphemeralContainers[j].Name,
				tryPrevious: false,
			})
		}
	}

	if len(containerJobs) > 0 {
		var nextIdx atomic.Int64
		workers := min(podLogDumpConcurrency, len(containerJobs))
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				ws := &podLogWorkerState{
					copyBuf: make([]byte, podLogCopyBufSize),
				}
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(containerJobs) {
						return
					}
					if err := d.dumpContainer(ctx, containerJobs[idx], ws); err != nil {
						mu.Lock()
						dumpErr = errors.Join(dumpErr, err)
						errMsgs = append(errMsgs, err.Error())
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
	}

	updateDumpSummary(d.artifactsDir, func(s *DumpSummary) {
		if s.Kubernetes == nil {
			s.Kubernetes = &KubernetesDumpSummary{}
		}
		s.Kubernetes.TotalPods = len(allPods.Items)
		if len(unhealthy) > maxSummaryUnhealthyPods {
			s.Kubernetes.UnhealthyTruncated = len(unhealthy) - maxSummaryUnhealthyPods
			s.Kubernetes.UnhealthyPods = unhealthy[:maxSummaryUnhealthyPods]
		} else {
			s.Kubernetes.UnhealthyPods = unhealthy
		}
		s.Errors = append(s.Errors, errMsgs...)
	})

	return dumpErr
}

func collectUnhealthyPods(pods []podLite) []PodIssueSummary {
	var issues []PodIssueSummary
	for i := range pods {
		pod := &pods[i]
		var totalRestarts int32
		unready := false
		for _, cs := range pod.Status.InitContainerStatuses {
			totalRestarts += cs.RestartCount
			if !cs.Ready && pod.Status.Phase != "Succeeded" {
				unready = true
			}
		}
		for _, cs := range pod.Status.ContainerStatuses {
			totalRestarts += cs.RestartCount
			if !cs.Ready && pod.Status.Phase != "Succeeded" {
				unready = true
			}
		}
		if (pod.Status.Phase != "Running" && pod.Status.Phase != "Succeeded") || totalRestarts > 0 || unready {
			issues = append(issues, PodIssueSummary{
				Namespace: pod.Metadata.Namespace,
				Name:      pod.Metadata.Name,
				Phase:     pod.Status.Phase,
				Restarts:  totalRestarts,
				LogDir:    path.Join("cluster-info", pod.Metadata.Namespace, pod.Metadata.Name),
			})
		}
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Namespace != issues[j].Namespace {
			return issues[i].Namespace < issues[j].Namespace
		}
		return issues[i].Name < issues[j].Name
	})
	return issues
}

func (d *podLogDumper) dumpContainer(ctx context.Context, job containerLogJob, ws *podLogWorkerState) error {
	var containerErr error
	podDir := filepath.Join(d.artifactsDir, "cluster-info", job.namespace, job.podName)
	basePath := filepath.Join(podDir, job.container)

	if job.tryPrevious {
		if err := d.streamContainerLog(ctx, job.namespace, job.podName, job.container, true, podDir, basePath+".previous.log", ws); err != nil {
			containerErr = errors.Join(containerErr, err)
		}
	}
	if err := d.streamContainerLog(ctx, job.namespace, job.podName, job.container, false, podDir, basePath+".log", ws); err != nil {
		containerErr = errors.Join(containerErr, err)
	}
	return containerErr
}

func (d *podLogDumper) streamContainerLog(ctx context.Context, namespace, podName, container string, previous bool, podDir string, destPath string, ws *podLogWorkerState) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	reqPath := "/api/v1/namespaces/" + url.PathEscape(namespace) +
		"/pods/" + url.PathEscape(podName) + "/log"
	rawQuery := "container=" + url.QueryEscape(container)
	if previous {
		rawQuery += "&previous=true"
	}
	resp, err := doWithRetry(ctx, d.httpClient, func() (*http.Request, error) {
		return d.newGETRequest(ctx, reqPath, rawQuery, false), nil
	})
	if err != nil {
		kind := "current"
		if previous {
			kind = "previous"
		}
		return fmt.Errorf("getting pod logs for the %s instance of %s/%s (%s): %w", kind, namespace, podName, container, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound {
		drainReader(resp.Body, ws.copyBuf)
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		drainReader(resp.Body, ws.copyBuf)
		kind := "current"
		if previous {
			kind = "previous"
		}
		return fmt.Errorf("getting pod logs for the %s instance of %s/%s (%s): unexpected HTTP status %d", kind, namespace, podName, container, resp.StatusCode)
	}

	if ws.bw == nil {
		ws.bw = bufio.NewWriterSize(io.Discard, defaultFileBufSize)
	}
	ws.lf.Reset(destPath, 0o600, ws.bw)
	_, dirReady := d.createdDirs.Load(podDir)
	ws.lf.SetDirReady(dirReady)
	_, copyErr := io.CopyBuffer(&ws.lf.sw, resp.Body, ws.copyBuf)

	if copyErr != nil {
		// Preserve partial logs already received before a mid-stream error or timeout;
		// only remove the file if zero bytes were written.
		if ws.lf.Written() > 0 {
			if !dirReady && ws.lf.dirReady {
				d.createdDirs.Store(podDir, struct{}{})
			}
			_ = ws.lf.Close()
		} else {
			ws.lf.Abort()
		}
		kind := "current"
		if previous {
			kind = "previous"
		}
		return fmt.Errorf("streaming pod logs for the %s instance of %s/%s (%s): %w", kind, namespace, podName, container, copyErr)
	}
	if !dirReady && ws.lf.dirReady {
		d.createdDirs.Store(podDir, struct{}{})
	}
	return ws.lf.Close()
}

// drainReader drains r using the caller's scratch buffer so HTTP keep-alive connections
// can be reused without triggering io.Discard's internal blackHolePool allocations
// (io.CopyBuffer bypasses buf when dst implements io.ReaderFrom, which io.Discard does).
func drainReader(r io.Reader, buf []byte) {
	for {
		if _, err := r.Read(buf); err != nil {
			return
		}
	}
}
