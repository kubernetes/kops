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
	"cmp"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"k8s.io/klog/v2"
)

// Bounds keep dump-summary.json compact and deterministic even when workers
// complete out of order. Aggregate counters (NodeCounts, Kubernetes.Objects)
// always cover the full run, including entries omitted from detail slices.
const (
	summarySchemaVersion = 1
	maxSummaryDetails    = 100
	maxSummaryNodes      = 500
	maxSummaryMessage    = 512
	maxGroupFailures     = 5
)

type summary struct {
	SchemaVersion int            `json:"schemaVersion"`
	CloudGroups   []groupSummary `json:"cloudInstanceGroups"`
	Nodes         []nodeSummary  `json:"nodes"`
	NodeCounts    map[string]int `json:"nodeCounts"`
	Kubernetes    kubeSummary    `json:"kubernetes"`
	Errors        []string       `json:"errors"`
	Artifacts     []string       `json:"artifacts"`
	Truncated     bool           `json:"truncated,omitempty"`
}

type groupSummary struct {
	Name        string   `json:"name"`
	Target      int      `json:"target"`
	Instances   int      `json:"instances"`
	Registered  int      `json:"registered"`
	NeedsUpdate int      `json:"needsUpdate"`
	Failures    []string `json:"failures,omitempty"`
}

type nodeSummary struct {
	Name      string `json:"name"`
	Instance  string `json:"instance,omitempty"`
	Status    string `json:"status"`
	Directory string `json:"directory,omitempty"`
}

type kubeSummary struct {
	Namespaces    int            `json:"namespaces"`
	Objects       int            `json:"objects"`
	Resources     map[string]int `json:"resources"`
	UnhealthyPods []podSummary   `json:"unhealthyPods"`
}

type podSummary struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"name"`
	Phase        string `json:"phase"`
	Reason       string `json:"reason,omitempty"`
	Restarts     int64  `json:"restarts"`
	LogDirectory string `json:"logDirectory"`
}

func newSummary() summary {
	return summary{
		SchemaVersion: summarySchemaVersion,
		CloudGroups:   []groupSummary{},
		Nodes:         []nodeSummary{},
		NodeCounts:    make(map[string]int),
		Kubernetes: kubeSummary{
			Resources:     make(map[string]int),
			UnhealthyPods: []podSummary{},
		},
		Errors:    []string{},
		Artifacts: []string{},
	}
}

// insertDetail inserts item into a sorted, deduplicated slice capped at limit,
// retaining the lexicographically smallest keys regardless of arrival order.
func insertDetail[T any](items *[]T, item T, limit int, key func(T) string) (truncated bool) {
	s := *items
	i, found := slices.BinarySearchFunc(s, key(item), func(v T, k string) int {
		return cmp.Compare(key(v), k)
	})
	if found {
		return false
	}
	if len(s) == limit {
		if i == limit {
			return true
		}
		s = s[:limit-1]
		truncated = true
	}
	*items = slices.Insert(s, i, item)
	return truncated
}

func stringKey(s string) string { return s }

// bounded truncates s to at most maxBytes at a UTF-8 rune boundary, appending
// "..." when truncation occurs.
func bounded(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes - len("...")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

type sanitizedError struct {
	err error
}

func (e sanitizedError) Error() string { return sanitizeText(e.err.Error()) }
func (e sanitizedError) Unwrap() error { return e.err }

// SanitizedError wraps err so Error() strips terminal escapes and redacts
// credentials while preserving errors.Is and errors.As matching.
func SanitizedError(err error) error {
	if err == nil {
		return nil
	}
	return sanitizedError{err: err}
}

// RecordError splits joined worker errors, sanitizes and deduplicates each
// message into the diagnostic summary, and logs newly seen errors.
func (a *Artifacts) RecordError(err error) {
	if err == nil {
		return
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			a.RecordError(child)
		}
		return
	}
	msg := bounded(strings.TrimSpace(sanitizeText(err.Error())), maxSummaryMessage)
	if msg == "" {
		return
	}

	a.mu.Lock()
	before := len(a.summary.Errors)
	if insertDetail(&a.summary.Errors, msg, maxSummaryDetails, stringKey) {
		a.summary.Truncated = true
	}
	newlyAdded := len(a.summary.Errors) > before
	a.mu.Unlock()

	if newlyAdded {
		klog.Warning(msg)
	}
}

func (a *Artifacts) recordArtifact(rel string) {
	topLevel, _, _ := strings.Cut(rel, "/")
	a.mu.Lock()
	defer a.mu.Unlock()
	if insertDetail(&a.summary.Artifacts, topLevel, maxSummaryNodes+2, stringKey) {
		a.summary.Truncated = true
	}
}

func (a *Artifacts) addNode(n nodeSummary) {
	if !safeComponent(n.Name) {
		n.Name = bounded(sanitizeText(n.Name), 255)
	}
	if n.Instance != "" && !safeComponent(n.Instance) {
		n.Instance = bounded(sanitizeText(n.Instance), 255)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.summary.NodeCounts[n.Status]++
	if insertDetail(&a.summary.Nodes, n, maxSummaryNodes, func(n nodeSummary) string { return n.Name }) {
		a.summary.Truncated = true
	}
}

func (a *Artifacts) addPod(p podSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if insertDetail(&a.summary.Kubernetes.UnhealthyPods, p, maxSummaryDetails, func(p podSummary) string { return p.LogDirectory }) {
		a.summary.Truncated = true
	}
}

func (a *Artifacts) addResources(namespace, resource string, count int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := &a.summary.Kubernetes
	if namespace == "" && resource == "namespaces" {
		k.Namespaces = count
	}
	k.Objects += count
	if _, ok := k.Resources[resource]; !ok && len(k.Resources) == maxSummaryDetails {
		a.summary.Truncated = true
		largest := ""
		for key := range k.Resources {
			largest = max(key, largest)
		}
		if resource > largest {
			return
		}
		delete(k.Resources, largest)
	}
	k.Resources[resource] += count
}

// writeSummaryLocked atomically writes SummaryFileName while a.mu is held.
// Calling writeFile with SummaryFileName never invokes recordArtifact, so it
// cannot re-enter a.mu.
func (a *Artifacts) writeSummaryLocked() error {
	return a.writeFile(SummaryFileName, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(&a.summary)
	})
}

func (a *Artifacts) writeSummary() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writeSummaryLocked()
}
