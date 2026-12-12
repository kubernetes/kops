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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

const (
	resourceDumpConcurrency = 20
	maxRateLimitRetries     = 2
	maxRetryAfterDelay      = 5 * time.Second
	baseRetryAfterDelay     = 100 * time.Millisecond
	maxDrainBodyBytes       = 4 << 10
)

type dumpResource struct {
	gvr        schema.GroupVersionResource
	namespaced bool
}

// resourceTransport applies a single bounded retry budget for HTTP 429
// responses across discovery, list, and log requests. By default client-go
// retries 429 ten times when Retry-After is present and zero times when absent.
type resourceTransport struct {
	base http.RoundTripper
}

func (t resourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return t.base.RoundTrip(req)
	}

	for attempt := 0; ; attempt++ {
		resp, err := t.base.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}

		after := resp.Header.Get("Retry-After")
		// Remove Retry-After so client-go does not start its own retry loop.
		resp.Header.Del("Retry-After")
		if attempt >= maxRateLimitRetries {
			return resp, nil
		}

		delay, ok := parseRetryDelay(after, attempt)
		if !ok {
			return resp, nil
		}

		// Drain small error bodies so HTTP/1.1 keep-alive connections are reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBodyBytes))
		_ = resp.Body.Close()

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-req.Context().Done():
				timer.Stop()
				return nil, req.Context().Err()
			case <-timer.C:
			}
		} else if err := req.Context().Err(); err != nil {
			return nil, err
		}
	}
}

// parseRetryDelay determines the backoff duration for a 429 response. It
// returns ok == false when the server requests a delay longer than
// maxRetryAfterDelay so callers fail promptly instead of retrying early.
func parseRetryDelay(retryAfter string, attempt int) (time.Duration, bool) {
	if retryAfter != "" {
		if seconds, err := strconv.ParseUint(retryAfter, 10, 64); err == nil {
			if seconds > uint64(maxRetryAfterDelay/time.Second) {
				return 0, false
			}
			return time.Duration(seconds) * time.Second, true
		}
		if until, err := http.ParseTime(retryAfter); err == nil {
			delay := time.Until(until)
			if delay > maxRetryAfterDelay {
				return 0, false
			}
			if delay < 0 {
				delay = 0
			}
			return delay, true
		}
	}

	delay := baseRetryAfterDelay << attempt
	// Add jitter in [0, delay/2] to spread retries across concurrent workers.
	jitter := time.Duration(rand.Int64N(int64(delay/2) + 1))
	return delay + jitter, true
}

func (k *KubernetesDumper) dumpResources(ctx context.Context) error {
	client, err := dynamic.NewForConfigAndClient(k.config, k.listHTTPClient)
	if err != nil {
		return fmt.Errorf("creating dynamic client: %w", err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfigAndClient(k.config, k.listHTTPClient)
	if err != nil {
		return fmt.Errorf("creating discovery client: %w", err)
	}
	resources, discoveryErr := discoverDumpResources(ctx, discoveryClient)

	// Fetch namespaces at most once for both cluster-info/namespaces.<ext> and
	// per-namespace RBAC fallback.
	namespaces := sync.OnceValues(func() ([]string, error) {
		list, err := client.Resource(v1.SchemeGroupVersion.WithResource("namespaces")).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("listing namespaces: %w", err)
		}
		names := make([]string, 0, len(list.Items))
		var errs []error
		for i := range list.Items {
			name := list.Items[i].GetName()
			if !safeComponent(name) {
				errs = append(errs, fmt.Errorf("invalid namespace %q", name))
				continue
			}
			names = append(names, name)
		}
		errs = append(errs, k.writeResourceList(ctx, "namespaces", false, list))
		return names, errors.Join(errs...)
	})

	dumpErr := parallel(ctx, resourceDumpConcurrency, maps.Values(resources), func(r dumpResource) error {
		return k.dumpSingleResource(ctx, client, namespaces, r)
	})
	return errors.Join(discoveryErr, dumpErr)
}

func (k *KubernetesDumper) dumpSingleResource(
	ctx context.Context,
	client dynamic.Interface,
	namespaces func() ([]string, error),
	r dumpResource,
) error {
	name := r.gvr.GroupResource().String()
	var listErr error

	switch r.gvr {
	case v1.SchemeGroupVersion.WithResource("namespaces"):
		_, err := namespaces()
		return err
	case v1.SchemeGroupVersion.WithResource("nodes"):
		nodes, err := k.nodes()
		if err == nil {
			return k.writeNodes(nodes)
		}
		listErr = err
	case v1.SchemeGroupVersion.WithResource("pods"):
		pods, err := k.pods()
		if err == nil {
			return k.writePods(ctx, pods)
		}
		listErr = err
	}

	lister := client.Resource(r.gvr)
	// Retry via dynamic client only if the typed snapshot failed with a
	// non-API error (e.g. decoding); do not repeat HTTP errors or 429s.
	var status apierrors.APIStatus
	if listErr == nil || (!errors.As(listErr, &status) && ctx.Err() == nil) {
		list, err := lister.List(ctx, metav1.ListOptions{})
		if err == nil {
			return k.writeResourceList(ctx, name, r.namespaced, list)
		}
		listErr = err
	}

	if !r.namespaced || !apierrors.IsForbidden(listErr) {
		return fmt.Errorf("listing %s: %w", name, listErr)
	}

	// Cluster-wide list denied: fall back to listing accessible namespaces.
	names, nsErr := namespaces()
	if len(names) == 0 {
		return errors.Join(fmt.Errorf("listing %s: %w", name, listErr), nsErr)
	}

	var errs []error
	for _, ns := range names {
		if ctx.Err() != nil {
			break
		}
		list, err := lister.Namespace(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			errs = append(errs, fmt.Errorf("listing %s in %s: %w", name, ns, err))
			continue
		}
		if err := k.writeResourceList(ctx, name, true, list); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// discoverDumpResources discovers all listable resources across preferred and
// non-preferred API versions without duplicates. It uses aggregated discovery
// when available and bounds per-version fan-out on older clusters.
func discoverDumpResources(ctx context.Context, d *discovery.DiscoveryClient) (map[schema.GroupResource]dumpResource, error) {
	groups, aggregated, stale, err := d.GroupsAndMaybeResourcesWithContext(ctx)
	var errs []error
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, fmt.Errorf("discovering API groups: %w", err))
	}

	// Preserve partial groups when /apis fails, and ensure core v1 is attempted.
	if groups == nil {
		groups = &metav1.APIGroupList{}
	}
	hasCoreV1 := false
	for _, g := range groups.Groups {
		if g.Name == "" {
			hasCoreV1 = true
			break
		}
	}
	if !hasCoreV1 {
		groups.Groups = append(groups.Groups, metav1.APIGroup{
			Versions:         []metav1.GroupVersionForDiscovery{{Version: "v1"}},
			PreferredVersion: metav1.GroupVersionForDiscovery{Version: "v1"},
		})
	}

	if len(stale) != 0 {
		errs = append(errs, &discovery.ErrGroupDiscoveryFailed{Groups: stale})
	}

	type versionEntry struct {
		gv        schema.GroupVersion
		preferred bool
		list      *metav1.APIResourceList
	}

	var versions []versionEntry
	for _, group := range groups.Groups {
		for _, v := range group.Versions {
			gv := schema.GroupVersion{Group: group.Name, Version: v.Version}
			if (gv.Group != "" && !safeComponent(gv.Group)) || !safeComponent(gv.Version) {
				errs = append(errs, fmt.Errorf("invalid API group version %q", gv))
				continue
			}
			versions = append(versions, versionEntry{
				gv:        gv,
				preferred: v.Version == group.PreferredVersion.Version,
				list:      aggregated[gv],
			})
		}
	}

	if aggregated == nil {
		discErr := parallel(ctx, resourceDumpConcurrency, pointers(versions), func(v *versionEntry) error {
			list, err := d.ServerResourcesForGroupVersionWithContext(ctx, v.gv.String())
			if err != nil {
				return fmt.Errorf("discovering %s: %w", v.gv, err)
			}
			v.list = list
			return nil
		})
		errs = append(errs, discErr)
	}

	// Select versions in deterministic server order after discovery completes
	// so worker scheduling never influences which non-preferred version wins.
	resources := make(map[schema.GroupResource]dumpResource)
	for _, v := range versions {
		if v.list == nil {
			continue
		}
		for _, r := range v.list.APIResources {
			switch r.Name {
			case "componentstatuses", "podtemplates", "replicationcontrollers", "controllerrevisions":
				continue
			}
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") {
				continue
			}
			if !safeComponent(r.Name) {
				errs = append(errs, fmt.Errorf("invalid resource name %q", r.Name))
				continue
			}
			gvr := v.gv.WithResource(r.Name)
			if _, exists := resources[gvr.GroupResource()]; !exists || v.preferred {
				resources[gvr.GroupResource()] = dumpResource{
					gvr:        gvr,
					namespaced: r.Namespaced,
				}
			}
		}
	}
	return resources, errors.Join(errs...)
}

// writeNodes encodes the shared Node snapshot without mutating the original
// slice elements.
func (k *KubernetesDumper) writeNodes(nodes *v1.NodeList) error {
	list := *nodes
	list.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"}
	list.Items = slices.Clone(nodes.Items)
	for i := range list.Items {
		list.Items[i].TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}
		list.Items[i].ManagedFields = nil
	}
	return k.writeResource("", "nodes", len(list.Items), &list)
}

// writePods splits the shared Pod snapshot into per-namespace artifacts without
// mutating the original slice elements.
func (k *KubernetesDumper) writePods(ctx context.Context, pods *v1.PodList) error {
	byNamespace := make(map[string][]int)
	for i := range pods.Items {
		ns := pods.Items[i].Namespace
		byNamespace[ns] = append(byNamespace[ns], i)
	}
	var errs []error
	for ns, indices := range byNamespace {
		if ctx.Err() != nil {
			break
		}
		if !safeComponent(ns) {
			errs = append(errs, fmt.Errorf("invalid pod namespace %q", ns))
			continue
		}
		list := *pods
		list.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}
		list.Items = make([]v1.Pod, len(indices))
		for i, idx := range indices {
			list.Items[i] = pods.Items[idx]
			list.Items[i].TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}
			list.Items[i].ManagedFields = nil
		}
		if err := k.writeResource(ns, "pods", len(indices), &list); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (k *KubernetesDumper) writeResourceList(ctx context.Context, name string, namespaced bool, list *unstructured.UnstructuredList) error {
	if len(list.Items) == 0 {
		return nil
	}

	byNamespace := make(map[string][]map[string]any)
	for i := range list.Items {
		item := &list.Items[i]
		var ns string
		if namespaced {
			ns = item.GetNamespace()
		}
		sanitizeUnstructuredObject(name, item)
		byNamespace[ns] = append(byNamespace[ns], item.Object)
	}

	var errs []error
	for ns, items := range byNamespace {
		if ctx.Err() != nil {
			break
		}
		if namespaced && !safeComponent(ns) {
			errs = append(errs, fmt.Errorf("invalid namespace %q for %s", ns, name))
			continue
		}
		list.Object["items"] = items
		if err := k.writeResource(ns, name, len(items), list.Object); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sanitizeUnstructuredObject strips managedFields and redacts sensitive Secret
// fields and annotations in place while preserving keys for troubleshooting.
func sanitizeUnstructuredObject(resourceName string, item *unstructured.Unstructured) {
	metadata, _ := item.Object["metadata"].(map[string]any)
	delete(metadata, "managedFields")

	if resourceName != "secrets" && item.GetKind() != "Secret" {
		return
	}

	// Fail closed on Secret annotations (including last-applied-configuration),
	// preserving only known non-sensitive Kubernetes service account metadata.
	if annotations, ok := metadata["annotations"].(map[string]any); ok {
		for key := range annotations {
			switch key {
			case "kubernetes.io/service-account.name", "kubernetes.io/service-account.uid":
			default:
				annotations[key] = "REDACTED"
			}
		}
	}

	for _, field := range []string{"data", "stringData"} {
		data, ok := item.Object[field].(map[string]any)
		if !ok {
			delete(item.Object, field)
			continue
		}
		for key := range data {
			data[key] = "REDACTED"
		}
	}
}

func (k *KubernetesDumper) writeResource(ns, name string, count int, list any) error {
	if count == 0 {
		return nil
	}
	rel := path.Join("cluster-info", ns, name+"."+k.output)
	err := k.artifacts.writeFile(rel, func(w io.Writer) error {
		return encodeResourceList(w, k.output, list)
	})
	if err != nil {
		return fmt.Errorf("writing %s: %w", rel, err)
	}
	k.artifacts.addResources(ns, name, count)
	return nil
}

func encodeResourceList(w io.Writer, format string, list any) error {
	if format == "json" {
		return json.NewEncoder(w).Encode(list)
	}
	data, err := yaml.Marshal(list)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
