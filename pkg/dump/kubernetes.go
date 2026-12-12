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
	"iter"
	"net/http"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

const (
	defaultAPIRequestTimeout = time.Minute
	defaultAPIQPS            = 50
	defaultAPIBurst          = 100
)

// KubernetesDumper collects Kubernetes API resources and container logs into an
// Artifacts directory using shared, read-only node and pod snapshots so each
// collection is fetched at most once.
type KubernetesDumper struct {
	artifacts      *Artifacts
	config         *rest.Config
	listHTTPClient *http.Client
	listClient     *coreclient.CoreV1Client
	logClient      *coreclient.CoreV1Client
	output         string

	nodes func() (*v1.NodeList, error)
	pods  func() (*v1.PodList, error)
}

// NewKubernetesDumper constructs a KubernetesDumper without mutating config.
// API discovery and list requests use a per-request HTTP timeout, while pod log
// streams share the same underlying transport without a total-body HTTP timeout
// so large container logs can stream to completion under context deadlines.
func NewKubernetesDumper(ctx context.Context, config *rest.Config, output string, artifacts *Artifacts) (*KubernetesDumper, error) {
	cfg := rest.CopyConfig(config)
	cfg.QPS = defaultAPIQPS
	cfg.Burst = defaultAPIBurst
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultAPIRequestTimeout
	}
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return resourceTransport{base: rt}
	})

	listHTTPClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating Kubernetes transport: %w", err)
	}
	listClient, err := coreclient.NewForConfigAndClient(cfg, listHTTPClient)
	if err != nil {
		return nil, fmt.Errorf("creating Kubernetes list client: %w", err)
	}

	// Share the connection pool and TLS/auth transport without enforcing a
	// short total-response timeout on streaming pod log downloads.
	logCfg := rest.CopyConfig(cfg)
	logCfg.Timeout = 0
	logHTTPClient := &http.Client{Transport: listHTTPClient.Transport}
	logClient, err := coreclient.NewForConfigAndClient(logCfg, logHTTPClient)
	if err != nil {
		return nil, fmt.Errorf("creating Kubernetes log client: %w", err)
	}

	return &KubernetesDumper{
		artifacts:      artifacts,
		config:         cfg,
		listHTTPClient: listHTTPClient,
		listClient:     listClient,
		logClient:      logClient,
		output:         output,
		nodes: sync.OnceValues(func() (*v1.NodeList, error) {
			return listClient.Nodes().List(ctx, metav1.ListOptions{})
		}),
		pods: sync.OnceValues(func() (*v1.PodList, error) {
			return listClient.Pods(v1.NamespaceAll).List(ctx, metav1.ListOptions{})
		}),
	}, nil
}

// Nodes returns the cached cluster Node snapshot, recording any list error in
// the artifact summary.
func (k *KubernetesDumper) Nodes() []v1.Node {
	nodes, err := k.nodes()
	if err != nil {
		k.artifacts.RecordError(fmt.Errorf("listing nodes: %w", err))
		return nil
	}
	return nodes.Items
}

// Dump runs Kubernetes resource collection and pod log collection concurrently.
// Failures in one collector are recorded without canceling the other.
func (k *KubernetesDumper) Dump(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() {
		k.artifacts.RecordError(k.dumpResources(ctx))
	})
	k.artifacts.RecordError(k.dumpLogs(ctx))
	wg.Wait()
}

func pointers[T any](items []T) iter.Seq[*T] {
	return func(yield func(*T) bool) {
		for i := range items {
			if !yield(&items[i]) {
				return
			}
		}
	}
}

// parallel runs work concurrently over jobs using at most workers goroutines.
// Joining workers rather than counting results guarantees that skipped items
// (such as HTTP 403 responses) can never deadlock the producer.
func parallel[T any](ctx context.Context, workers int, jobs iter.Seq[T], work func(T) error) error {
	if workers < 1 {
		workers = 1
	}

	queue := make(chan T)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error

	for range workers {
		wg.Go(func() {
			for job := range queue {
				if ctx.Err() != nil {
					return
				}
				if err := work(job); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		})
	}

	for job := range jobs {
		select {
		case <-ctx.Done():
		case queue <- job:
			continue
		}
		break
	}
	close(queue)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
