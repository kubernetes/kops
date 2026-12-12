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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	yamlv3 "go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

const (
	resourceDumpConcurrency = 16
	responseHeaderTimeout   = 30 * time.Second
	maxHTTPAttempts         = 5
	maxRetryAfterDelay      = 10 * time.Second
)

var ignoredResources = map[string]struct{}{
	"componentstatuses":      {},
	"podtemplates":           {},
	"replicationcontrollers": {},
	"controllerrevisions":    {},
}

type gvrNamespace struct {
	namespace string
	gvr       schema.GroupVersionResource
}

func (d *gvrNamespace) String() string {
	var gr string
	if d.gvr.Group == "" {
		gr = d.gvr.Resource
	} else {
		gr = fmt.Sprintf("%v.%v", d.gvr.Group, d.gvr.Resource)
	}
	return path.Join(d.namespace, gr)
}

func (d *gvrNamespace) restPath() string {
	var base string
	if d.gvr.Group == "" {
		base = "/api/" + d.gvr.Version
	} else {
		base = "/apis/" + d.gvr.Group + "/" + d.gvr.Version
	}
	if d.namespace != "" {
		return base + "/namespaces/" + d.namespace + "/" + d.gvr.Resource
	}
	return base + "/" + d.gvr.Resource
}

type resourceDumper struct {
	httpClient   *http.Client
	scheme       string
	host         string
	basePath     string
	output       string
	artifactsDir string
	createdDirs  sync.Map
}

type apiVersionsLite struct {
	Versions []string `json:"versions"`
}

type apiGroupVersionLite struct {
	GroupVersion string `json:"groupVersion"`
	Version      string `json:"version"`
}

type apiGroupListLite struct {
	Groups []struct {
		Name             string                `json:"name"`
		Versions         []apiGroupVersionLite `json:"versions"`
		PreferredVersion apiGroupVersionLite   `json:"preferredVersion"`
	} `json:"groups"`
}

type apiResourceListLite struct {
	GroupVersion string            `json:"groupVersion"`
	APIResources []apiResourceLite `json:"resources"`
}

type apiResourceLite struct {
	Name       string   `json:"name"`
	Namespaced bool     `json:"namespaced"`
	Verbs      []string `json:"verbs"`
}

func NewResourceDumper(k8sConfig *rest.Config, output, artifactsDir string) (*resourceDumper, error) {
	cfg := rest.CopyConfig(k8sConfig)
	hostURL, _, err := rest.DefaultServerURL(cfg.Host, "", schema.GroupVersion{}, true)
	if err != nil {
		return nil, fmt.Errorf("parsing server URL %q: %w", cfg.Host, err)
	}
	httpClient, err := newK8sHTTPClient(cfg, resourceDumpConcurrency)
	if err != nil {
		return nil, fmt.Errorf("creating http client: %w", err)
	}
	if output == "" {
		output = "yaml"
	}
	return &resourceDumper{
		httpClient:   httpClient,
		scheme:       hostURL.Scheme,
		host:         hostURL.Host,
		basePath:     strings.TrimRight(hostURL.Path, "/"),
		output:       output,
		artifactsDir: artifactsDir,
	}, nil
}

var acceptJSONHeader = []string{"application/json"}

func (d *resourceDumper) newGETRequest(ctx context.Context, reqPath string) *http.Request {
	req := http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Scheme: d.scheme,
			Host:   d.host,
			Path:   d.basePath + reqPath,
		},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Accept": acceptJSONHeader},
		Host:       d.host,
	}
	return req.WithContext(ctx)
}

func (d *resourceDumper) getJSON(ctx context.Context, urlPath string, dst any) error {
	resp, err := doWithRetry(ctx, d.httpClient, func() (*http.Request, error) {
		return d.newGETRequest(ctx, urlPath), nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("GET %s: unexpected HTTP status %d", urlPath, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

// discoverPreferredResources mirrors client-go's ServerPreferredResources semantics:
// it queries all served versions of each group (preferring PreferredVersion first) so
// resources served only in non-preferred versions (such as alpha-only APIs) are included,
// while deduplicating resources that appear in multiple versions in favor of the preferred one.
// Partial group failures are returned in partialErr so callers can record them while still
// dumping every group that succeeded.
func (d *resourceDumper) discoverPreferredResources(ctx context.Context) ([]apiResourceListLite, error, error) {
	var (
		coreVersions apiVersionsLite
		apiGroups    apiGroupListLite
		coreErr      error
		groupsErr    error
		wg           sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		coreErr = d.getJSON(ctx, "/api", &coreVersions)
	}()
	go func() {
		defer wg.Done()
		groupsErr = d.getJSON(ctx, "/apis", &apiGroups)
	}()
	wg.Wait()

	if coreErr != nil && groupsErr != nil {
		return nil, nil, fmt.Errorf("discovering API groups: %w", errors.Join(coreErr, groupsErr))
	}

	var partialMu sync.Mutex
	var partialErr error
	recordPartial := func(err error) {
		if err == nil {
			return
		}
		partialMu.Lock()
		partialErr = errors.Join(partialErr, err)
		partialMu.Unlock()
	}
	if coreErr != nil {
		klog.Warningf("failed to discover core /api versions: %v", coreErr)
		recordPartial(fmt.Errorf("discovering /api: %w", coreErr))
	}
	if groupsErr != nil {
		klog.Warningf("failed to discover /apis groups: %v", groupsErr)
		recordPartial(fmt.Errorf("discovering /apis: %w", groupsErr))
	}

	type groupTarget struct {
		groupVersion string
		path         string
	}
	targets := make([]groupTarget, 0, len(coreVersions.Versions)+len(apiGroups.Groups))
	seenGV := make(map[string]struct{}, len(coreVersions.Versions)+len(apiGroups.Groups)*2)
	addTarget := func(gv, p string) {
		if gv == "" {
			return
		}
		if _, ok := seenGV[gv]; ok {
			return
		}
		seenGV[gv] = struct{}{}
		targets = append(targets, groupTarget{groupVersion: gv, path: p})
	}

	for _, v := range coreVersions.Versions {
		addTarget(v, "/api/"+v)
	}
	for _, g := range apiGroups.Groups {
		// Preferred version first so deduplication preserves preferred versions over older/alpha ones.
		if g.PreferredVersion.GroupVersion != "" {
			addTarget(g.PreferredVersion.GroupVersion, "/apis/"+g.PreferredVersion.GroupVersion)
		}
		for _, v := range g.Versions {
			if v.GroupVersion != "" {
				addTarget(v.GroupVersion, "/apis/"+v.GroupVersion)
			}
		}
	}

	results := make([]apiResourceListLite, len(targets))
	okFlags := make([]bool, len(targets))

	var fetchWG sync.WaitGroup
	var nextIdx atomic.Int64
	workers := min(resourceDumpConcurrency, max(1, len(targets)))
	fetchWG.Add(workers)
	for range workers {
		go func() {
			defer fetchWG.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(targets) {
					return
				}
				t := targets[idx]
				var list apiResourceListLite
				if err := d.getJSON(ctx, t.path, &list); err != nil {
					// Tolerate individual broken/unavailable aggregated API groups while surfacing the error.
					klog.Warningf("using incomplete list of API groups (failed %s): %v", t.groupVersion, err)
					recordPartial(fmt.Errorf("discovering API group %s: %w", t.groupVersion, err))
					continue
				}
				if list.GroupVersion == "" {
					list.GroupVersion = t.groupVersion
				}
				results[idx] = list
				okFlags[idx] = true
			}
		}()
	}
	fetchWG.Wait()

	out := make([]apiResourceListLite, 0, len(targets))
	for i, ok := range okFlags {
		if ok {
			out = append(out, results[i])
		}
	}
	return out, partialErr, nil
}

func (d *resourceDumper) fetchNamespaces(ctx context.Context) ([]string, map[string]any, error) {
	resp, err := doWithRetry(ctx, d.httpClient, func() (*http.Request, error) {
		return d.newGETRequest(ctx, "/api/v1/namespaces"), nil
	})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var scratch [512]byte
		drainReader(resp.Body, scratch[:])
		return nil, nil, fmt.Errorf("GET /api/v1/namespaces: unexpected HTTP status %d", resp.StatusCode)
	}
	var listObj map[string]any
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(&listObj); err != nil {
		return nil, nil, err
	}
	items, _ := listObj["items"].([]any)
	names := make([]string, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if metaMap, ok := m["metadata"].(map[string]any); ok {
			if name, _ := metaMap["name"].(string); name != "" {
				names = append(names, name)
			}
		}
	}
	return names, listObj, nil
}

func (d *resourceDumper) DumpResources(ctx context.Context) error {
	klog.Info("Dumping k8s resources")
	defer d.httpClient.CloseIdleConnections()

	// Fetch namespaces and API discovery concurrently.
	var (
		namespaceNames []string
		nsListObj      map[string]any
		nsErr          error
		resourceLists  []apiResourceListLite
		partialDiscErr error
		discErr        error
		initWG         sync.WaitGroup
	)
	initWG.Add(2)
	go func() {
		defer initWG.Done()
		namespaceNames, nsListObj, nsErr = d.fetchNamespaces(ctx)
	}()
	go func() {
		defer initWG.Done()
		resourceLists, partialDiscErr, discErr = d.discoverPreferredResources(ctx)
	}()
	initWG.Wait()

	if nsErr != nil {
		return fmt.Errorf("listing namespaces: %w", nsErr)
	}
	if discErr != nil {
		return fmt.Errorf("listing server preferred resources: %w", discErr)
	}

	gvrNamespaces, err := getGVRNamespaces(resourceLists, namespaceNames)
	if err != nil {
		return fmt.Errorf("getting GVR namespaces: %w", err)
	}

	var (
		wg            sync.WaitGroup
		mu            sync.Mutex
		dumpErr       error
		errMsgs       []string
		resourceFiles atomic.Int64
		nextIdx       atomic.Int64
	)
	if partialDiscErr != nil {
		dumpErr = errors.Join(dumpErr, partialDiscErr)
		errMsgs = append(errMsgs, partialDiscErr.Error())
	}

	type resWorkerState struct {
		bodyBuf bytes.Buffer
		bw      *bufio.Writer
	}

	// Reuse the already-decoded /api/v1/namespaces object concurrently with the worker
	// pool instead of fetching or decoding namespaces a second time.
	writeCachedNS := false
	if nsListObj != nil {
		filtered := gvrNamespaces[:0]
		for _, job := range gvrNamespaces {
			if job.namespace == "" && job.gvr.Group == "" && job.gvr.Resource == "namespaces" {
				writeCachedNS = true
				continue
			}
			filtered = append(filtered, job)
		}
		gvrNamespaces = filtered
	}

	if writeCachedNS {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var bw *bufio.Writer
			nsJob := gvrNamespace{gvr: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}}
			wrote, err := d.writeDecodedList(nsJob, nsListObj, &bw)
			if wrote {
				resourceFiles.Add(1)
			}
			if err != nil {
				mu.Lock()
				dumpErr = errors.Join(dumpErr, err)
				errMsgs = append(errMsgs, err.Error())
				mu.Unlock()
			}
		}()
	}

	if len(gvrNamespaces) > 0 {
		workers := min(resourceDumpConcurrency, len(gvrNamespaces))
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				ws := &resWorkerState{}
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(gvrNamespaces) {
						return
					}
					wrote, err := d.dumpOne(ctx, gvrNamespaces[idx], &ws.bodyBuf, &ws.bw)
					if wrote {
						resourceFiles.Add(1)
					}
					if err != nil {
						mu.Lock()
						dumpErr = errors.Join(dumpErr, err)
						errMsgs = append(errMsgs, err.Error())
						mu.Unlock()
					}
				}
			}()
		}
	}
	wg.Wait()

	updateDumpSummary(d.artifactsDir, func(s *DumpSummary) {
		if s.Kubernetes == nil {
			s.Kubernetes = &KubernetesDumpSummary{}
		}
		s.Kubernetes.Namespaces = len(namespaceNames)
		s.Kubernetes.ResourceFiles = int(resourceFiles.Load())
		s.Errors = append(s.Errors, errMsgs...)
	})

	return dumpErr
}

func (d *resourceDumper) dumpOne(ctx context.Context, job gvrNamespace, bodyBuf *bytes.Buffer, bwPtr **bufio.Writer) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	reqPath := job.restPath()
	resp, err := doWithRetry(ctx, d.httpClient, func() (*http.Request, error) {
		return d.newGETRequest(ctx, reqPath), nil
	})
	if err != nil {
		return false, fmt.Errorf("listing resources for %v: %w", job.String(), err)
	}
	bodyBuf.Reset()
	// Skip non-429 4xx responses (e.g. 403 Forbidden, 404 NotFound, 405 MethodNotAllowed).
	// 429 Too Many Requests is retried by doWithRetry and reported as an error if exhausted.
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
		var scratch [512]byte
		drainReader(resp.Body, scratch[:])
		_ = resp.Body.Close()
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var scratch [512]byte
		drainReader(resp.Body, scratch[:])
		_ = resp.Body.Close()
		return false, fmt.Errorf("listing resources for %v: unexpected HTTP status %d", job.String(), resp.StatusCode)
	}
	_, readErr := bodyBuf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return false, fmt.Errorf("reading resources for %v: %w", job.String(), readErr)
	}
	return d.writeRawList(job, bodyBuf.Bytes(), bwPtr)
}

func (d *resourceDumper) writeRawList(job gvrNamespace, raw []byte, bwPtr **bufio.Writer) (bool, error) {
	// Fast path: skip JSON decoding altogether for empty Kubernetes resource lists.
	if isEmptyListJSON(raw) {
		return false, nil
	}

	var listObj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&listObj); err != nil {
		return false, fmt.Errorf("decoding resources for %v: %w", job.String(), err)
	}
	return d.writeDecodedList(job, listObj, bwPtr)
}

func (d *resourceDumper) writeDecodedList(job gvrNamespace, listObj map[string]any, bwPtr **bufio.Writer) (bool, error) {
	items, _ := listObj["items"].([]any)
	if len(items) == 0 {
		return false, nil
	}

	isSecretList := job.gvr.Group == "" && job.gvr.Resource == "secrets"
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		sanitizeResourceMap(m, isSecretList)
	}

	resPath := filepath.Join(d.artifactsDir, "cluster-info", fmt.Sprintf("%v.%v", job.String(), d.output))
	resDir := filepath.Dir(resPath)
	if _, ok := d.createdDirs.Load(resDir); !ok {
		if err := os.MkdirAll(resDir, 0o755); err != nil {
			return false, fmt.Errorf("creating directory %q: %w", resDir, err)
		}
		d.createdDirs.Store(resDir, struct{}{})
	}

	f, err := os.OpenFile(resPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return false, fmt.Errorf("creating file %q: %w", resPath, err)
	}

	var encErr error
	var flushErr error
	if d.output == "yaml" {
		// Encode native maps directly via go.yaml.in/yaml/v3 (which already buffers
		// 16KB internally) without building a yaml/v3.Node AST; only strings that
		// trigger yaml/v3's literal-block bugs are wrapped in doubleQuotedYAMLString.
		normalized := normalizeForYAML(listObj)
		enc := yamlv3.NewEncoder(f)
		enc.SetIndent(2)
		encErr = enc.Encode(normalized)
		if closeErr := enc.Close(); encErr == nil {
			encErr = closeErr
		}
	} else {
		if *bwPtr == nil {
			*bwPtr = bufio.NewWriterSize(f, defaultFileBufSize)
		} else {
			(*bwPtr).Reset(f)
		}
		bw := *bwPtr
		enc := json.NewEncoder(bw)
		enc.SetIndent("", "  ")
		encErr = enc.Encode(listObj)
		flushErr = bw.Flush()
		bw.Reset(io.Discard)
	}

	closeErr := f.Close()

	if encErr != nil {
		_ = os.Remove(resPath)
		return false, fmt.Errorf("encoding resources for %v: %w", job.String(), encErr)
	}
	if flushErr != nil {
		_ = os.Remove(resPath)
		return false, fmt.Errorf("flushing resources for %v: %w", job.String(), flushErr)
	}
	if closeErr != nil {
		return false, fmt.Errorf("closing resources for %v: %w", job.String(), closeErr)
	}
	return true, nil
}

// doubleQuotedYAMLString forces go.yaml.in/yaml/v3 to emit a double-quoted scalar
// instead of a literal block scalar, working around yaml/v3's tab-indented and
// Unicode-separator literal-block bugs without allocating yaml/v3.Node ASTs.
type doubleQuotedYAMLString string

func (s doubleQuotedYAMLString) MarshalYAML() (any, error) {
	return &yamlv3.Node{
		Kind:  yamlv3.ScalarNode,
		Tag:   "!!str",
		Style: yamlv3.DoubleQuotedStyle,
		Value: string(s),
	}, nil
}

// normalizeForYAML prepares decoded JSON values in-place for go.yaml.in/yaml/v3:
// converts json.Number to native int64/uint64/float64, strips YAML-forbidden runes
// from map keys and values, and wraps only tab-first/Unicode-separator strings in
// doubleQuotedYAMLString.
func normalizeForYAML(v any) any {
	switch val := v.(type) {
	case map[string]any:
		var renamed map[string]string
		for k, elem := range val {
			val[k] = normalizeForYAML(elem)
			if sk := sanitizeYAMLString(k); sk != k {
				if renamed == nil {
					renamed = make(map[string]string)
				}
				renamed[k] = sk
			}
		}
		for oldK, newK := range renamed {
			val[newK] = val[oldK]
			delete(val, oldK)
		}
		return val
	case []any:
		for i, elem := range val {
			val[i] = normalizeForYAML(elem)
		}
		return val
	case json.Number:
		s := val.String()
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return iv
		}
		if uv, err := strconv.ParseUint(s, 10, 64); err == nil {
			return uv
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil {
			return fv
		}
		return s
	case string:
		clean := sanitizeYAMLString(val)
		if needsDoubleQuotedYAML(clean) {
			return doubleQuotedYAMLString(clean)
		}
		return clean
	default:
		return v
	}
}

func needsDoubleQuotedYAML(s string) bool {
	if strings.ContainsAny(s, "\u2028\u2029") {
		return true
	}
	// Work around go.yaml.in/yaml/v3 emitting unparseable literal blocks when a
	// multi-line string starts with a tab.
	if strings.ContainsRune(s, '\n') && (strings.HasPrefix(s, "\t") || strings.Contains(s, "\n\t")) {
		return true
	}
	return false
}

// sanitizeYAMLString replaces characters rejected or broken by YAML 1.1/1.2 parsers
// (DEL 0x7F, C1 controls U+0080..U+009F including NEL U+0085, and non-characters
// U+FFFE/U+FFFF) with U+FFFD so sigs.k8s.io/yaml and yaml/v3 always parse cleanly.
func sanitizeYAMLString(s string) string {
	for _, r := range s {
		if r == 0x7F || (r >= 0x80 && r <= 0x9F) || r == 0xFFFE || r == 0xFFFF {
			return strings.Map(func(r rune) rune {
				if r == 0x7F || (r >= 0x80 && r <= 0x9F) || r == 0xFFFE || r == 0xFFFF {
					return '\uFFFD'
				}
				return r
			}, s)
		}
	}
	return s
}

// doWithRetry executes an HTTP request and retries 429 Too Many Requests and transient
// 502/503/504 responses, honoring Retry-After headers and context cancellation.
func doWithRetry(ctx context.Context, client *http.Client, buildReq func() (*http.Request, error)) (*http.Response, error) {
	backoff := 100 * time.Millisecond
	for attempt := 0; attempt < maxHTTPAttempts; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if !isRetryableStatus(resp.StatusCode) || attempt == maxHTTPAttempts-1 {
			return resp, nil
		}
		delay := retryDelay(resp.Header.Get("Retry-After"), backoff)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, maxRetryAfterDelay)
	}
	return nil, errors.New("exhausted HTTP retry attempts")
}

func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests ||
		code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

func retryDelay(retryAfter string, fallback time.Duration) time.Duration {
	if retryAfter != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs >= 0 {
			d := time.Duration(secs) * time.Second
			if d > maxRetryAfterDelay {
				return maxRetryAfterDelay
			}
			return d
		}
		if when, err := http.ParseTime(retryAfter); err == nil {
			if d := time.Until(when); d > 0 {
				if d > maxRetryAfterDelay {
					return maxRetryAfterDelay
				}
				return d
			}
			return 0
		}
	}
	return fallback
}

// isEmptyListJSON detects empty Kubernetes *List responses without decoding JSON
// by scanning only top-level JSON object keys (depth 1) for "items": [] or null.
// Immune to nested "items":[] substrings inside item payloads.
func isEmptyListJSON(raw []byte) bool {
	n := len(raw)
	if n == 0 {
		return true
	}
	depth := 0
	inStr := false
	escaped := false
	for i := 0; i < n; i++ {
		b := raw[i]
		if inStr {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				inStr = false
			}
			continue
		}
		switch b {
		case '"':
			if depth == 1 && i+7 < n && string(raw[i:i+7]) == `"items"` {
				j := i + 7
				for j < n && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
					j++
				}
				if j < n && raw[j] == ':' {
					j++
					for j < n && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
						j++
					}
					if j < n && raw[j] == '[' {
						j++
						for j < n && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
							j++
						}
						return j < n && raw[j] == ']'
					}
					if j+4 <= n && string(raw[j:j+4]) == "null" {
						return true
					}
					return false
				}
			}
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
	}
	return false
}

func sanitizeResourceMap(m map[string]any, isSecretList bool) {
	if metaMap, ok := m["metadata"].(map[string]any); ok {
		delete(metaMap, "managedFields")
	}

	isSecret := isSecretList
	if !isSecret {
		if kind, _ := m["kind"].(string); kind == "Secret" {
			if apiVersion, _ := m["apiVersion"].(string); apiVersion == "" || apiVersion == "v1" {
				isSecret = true
			}
		}
	}
	if !isSecret {
		return
	}

	for _, field := range []string{"data", "stringData"} {
		if data, ok := m[field].(map[string]any); ok {
			for k := range data {
				data[k] = "REDACTED"
			}
		}
	}

	// Redact annotations on Secrets that can embed full raw Secret payloads
	// (e.g. kubectl.kubernetes.io/last-applied-configuration).
	if metaMap, ok := m["metadata"].(map[string]any); ok {
		if annotations, ok := metaMap["annotations"].(map[string]any); ok {
			for k := range annotations {
				lower := strings.ToLower(k)
				if strings.Contains(lower, "last-applied-configuration") || strings.Contains(lower, "secret") || strings.Contains(lower, "token") {
					annotations[k] = "REDACTED"
				}
			}
		}
	}
}

// newK8sHTTPClient builds a Kubernetes HTTP client backed by a private cloned
// *http.Transport (never mutating client-go's process-wide cached transport) whose
// connection pool matches worker concurrency and whose ResponseHeaderTimeout guards
// against wedged servers without cutting off slow streaming responses.
func newK8sHTTPClient(cfg *rest.Config, maxIdlePerHost int) (*http.Client, error) {
	// Respect caller-supplied custom transports without mutating them.
	if cfg.Transport != nil {
		return rest.HTTPClientFor(cfg)
	}
	tlsCfg, err := rest.TLSConfigFor(cfg)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	if cfg.Proxy != nil {
		tr.Proxy = cfg.Proxy
	}
	if cfg.Dial != nil {
		tr.DialContext = cfg.Dial
	}
	tr.MaxIdleConns = maxIdlePerHost * 2
	tr.MaxIdleConnsPerHost = maxIdlePerHost
	tr.ResponseHeaderTimeout = responseHeaderTimeout

	rt, err := rest.HTTPWrappersForConfig(cfg, tr)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: rt,
		Timeout:   cfg.Timeout,
	}, nil
}

func getGVRNamespaces(resourceLists []apiResourceListLite, namespaces []string) ([]gvrNamespace, error) {
	gvrNamespaces := make([]gvrNamespace, 0, len(resourceLists)*max(1, len(namespaces)))
	seenGR := make(map[schema.GroupResource]struct{}, len(resourceLists)*8)
	for _, resourceList := range resourceLists {
		gv, err := schema.ParseGroupVersion(resourceList.GroupVersion)
		if err != nil {
			return nil, err
		}
		for _, apiResource := range resourceList.APIResources {
			if strings.Contains(apiResource.Name, "/") {
				continue
			}
			if _, ok := ignoredResources[apiResource.Name]; ok || !slices.Contains(apiResource.Verbs, "list") {
				continue
			}
			// Deduplicate across versions of the same group (preferred version appears first).
			gr := schema.GroupResource{Group: gv.Group, Resource: apiResource.Name}
			if _, exists := seenGR[gr]; exists {
				continue
			}
			seenGR[gr] = struct{}{}

			gvr := schema.GroupVersionResource{
				Group:    gv.Group,
				Version:  gv.Version,
				Resource: apiResource.Name,
			}
			if apiResource.Namespaced {
				for _, ns := range namespaces {
					gvrNamespaces = append(gvrNamespaces, gvrNamespace{
						gvr:       gvr,
						namespace: ns,
					})
				}
			} else {
				gvrNamespaces = append(gvrNamespaces, gvrNamespace{gvr: gvr})
			}
		}
	}
	return gvrNamespaces, nil
}
