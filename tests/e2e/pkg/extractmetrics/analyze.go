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

package extractmetrics

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"k8s.io/kops/pkg/dump"
)

const maxScannerLineBytes = 4 * 1024 * 1024

// klog prefix: "I1211 22:39:07.865201 ..."
var klogTimestampRe = regexp.MustCompile(`^[IWEF](\d{2})(\d{2})\s+(\d{2}:\d{2}:\d{2}\.\d+)`)

// nodeBuilder accumulates metadata and milestone events for a single node during analysis.
type nodeBuilder struct {
	name          string
	instanceGroup string
	role          string
	machineType   string
	addresses     []string
	ready         bool
	events        []Event
}

// newNodeBuilder creates an empty nodeBuilder for the given node name.
func newNodeBuilder(name string) *nodeBuilder {
	return &nodeBuilder{
		name: name,
	}
}

// addEvent appends a milestone event for the node.
func (b *nodeBuilder) addEvent(name EventName, ts time.Time, source string) {
	if ts.IsZero() {
		return
	}
	b.events = append(b.events, Event{
		Name:      name,
		Timestamp: ts.UTC(),
		Source:    source,
	})
}

// hasEvent reports whether at least one event with the given name has been recorded.
func (b *nodeBuilder) hasEvent(name EventName) bool {
	for _, ev := range b.events {
		if ev.Name == name {
			return true
		}
	}
	return false
}

// addEventIfMissing appends a milestone event only if no event with that name has been recorded yet.
func (b *nodeBuilder) addEventIfMissing(name EventName, ts time.Time, source string) {
	if ts.IsZero() || b.hasEvent(name) {
		return
	}
	b.addEvent(name, ts, source)
}

// firstEvent returns the earliest recorded event with the given name.
func (b *nodeBuilder) firstEvent(name EventName) (Event, bool) {
	var earliest Event
	var found bool
	for _, ev := range b.events {
		if ev.Name != name {
			continue
		}
		if !found || ev.Timestamp.Before(earliest.Timestamp) {
			earliest = ev
			found = true
		}
	}
	return earliest, found
}

// logDir returns the directory holding the node's dumped logs. The dumper names it after the
// node when the cloud resource dump lists an instance under that name, and after one of the
// instance's IP addresses otherwise.
func (b *nodeBuilder) logDir(artifactsDir string) (string, bool) {
	for _, name := range append([]string{b.name}, b.addresses...) {
		dir := filepath.Join(artifactsDir, name)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, true
		}
	}
	return "", false
}

// refTime returns a known UTC reference timestamp for the node to infer calendar years in yearless log formats.
func (b *nodeBuilder) refTime() time.Time {
	for _, key := range []EventName{EventInstanceCreated, EventNodeRegistered, EventNodeReady, EventInstanceStarted} {
		if ev, ok := b.firstEvent(key); ok && !ev.Timestamp.IsZero() {
			return ev.Timestamp
		}
	}
	return time.Now().UTC()
}

// Analyze inspects an artifacts directory produced by kops toolbox dump / kubetest2-kops
// and returns per-node events, derived phase durations, and aggregate metrics.
func Analyze(artifactsDir string) (*Report, error) {
	builders := make(map[string]*nodeBuilder)
	getOrCreate := func(name string) *nodeBuilder {
		if b, ok := builders[name]; ok {
			return b
		}
		b := newNodeBuilder(name)
		builders[name] = b
		return b
	}

	if err := parseCloudInstanceGroups(artifactsDir, getOrCreate); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", dump.CloudInstanceGroupsFileName, err)
	}
	if err := parseToolboxDump(artifactsDir, getOrCreate); err != nil {
		return nil, fmt.Errorf("parsing toolbox-dump.yaml: %w", err)
	}
	if err := parseK8sNodes(artifactsDir, getOrCreate); err != nil {
		return nil, fmt.Errorf("parsing cluster-info/nodes.yaml: %w", err)
	}
	if err := discoverNodeDirs(artifactsDir, getOrCreate); err != nil {
		return nil, fmt.Errorf("discovering node log directories: %w", err)
	}

	// Parse per-node host logs now that reference timestamps (for year inference) are loaded.
	for _, b := range builders {
		nodeDir, ok := b.logDir(artifactsDir)
		if !ok {
			continue
		}
		name := filepath.Base(nodeDir)
		ref := b.refTime()
		if err := parseJournalLog(filepath.Join(nodeDir, "journal.log"), ref, b); err != nil {
			return nil, fmt.Errorf("parsing %s/journal.log: %w", name, err)
		}
		if !b.hasEvent(EventKernelBoot) {
			if err := parseKernLog(filepath.Join(nodeDir, "kern.log"), ref, b); err != nil {
				return nil, fmt.Errorf("parsing %s/kern.log: %w", name, err)
			}
		}
		if err := parseCloudInitOutput(filepath.Join(nodeDir, "cloud-init-output.log"), ref, b); err != nil {
			return nil, fmt.Errorf("parsing %s/cloud-init-output.log: %w", name, err)
		}
		if err := parseKopsConfigurationLog(filepath.Join(nodeDir, "kops-configuration.log"), ref, b); err != nil {
			return nil, fmt.Errorf("parsing %s/kops-configuration.log: %w", name, err)
		}
	}

	// Parse Kubernetes node events after host logs so events.yaml serves as a fallback for
	// kubelet_started (whole-second precision) while still overriding flapped NodeReady times.
	if err := parseK8sNodeEvents(artifactsDir, getOrCreate); err != nil {
		return nil, fmt.Errorf("parsing cluster-info/default/events.yaml: %w", err)
	}

	return buildReport(builders), nil
}

// discoverNodeDirs registers any per-node log subdirectories in artifactsDir that contain journal or nodeup logs.
func discoverNodeDirs(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "cluster-info" || name == "otlp" || strings.HasPrefix(name, "_") {
			continue
		}
		dir := filepath.Join(artifactsDir, name)
		if fileExists(filepath.Join(dir, "journal.log")) || fileExists(filepath.Join(dir, "kops-configuration.log")) {
			getOrCreate(name)
		}
	}
	return nil
}

// parseKlogTimestamp parses a klog line prefix (e.g. "I1211 22:39:07.865201") and resolves its year against ref.
func parseKlogTimestamp(line string, ref time.Time) (time.Time, bool) {
	m := klogTimestampRe.FindStringSubmatch(line)
	if len(m) != 4 {
		return time.Time{}, false
	}
	raw := fmt.Sprintf("2000-%s-%sT%sZ", m[1], m[2], m[3])
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return resolveYear(ts, ref), true
}

// resolveYear assigns the calendar year closest to ref, handling Dec 31 -> Jan 1 rollovers.
func resolveYear(ts time.Time, ref time.Time) time.Time {
	ref = ref.UTC()
	best := time.Date(ref.Year(), ts.Month(), ts.Day(), ts.Hour(), ts.Minute(), ts.Second(), ts.Nanosecond(), time.UTC)
	bestDiff := absDuration(best.Sub(ref))
	for _, year := range []int{ref.Year() - 1, ref.Year() + 1} {
		cand := time.Date(year, ts.Month(), ts.Day(), ts.Hour(), ts.Minute(), ts.Second(), ts.Nanosecond(), time.UTC)
		if d := absDuration(cand.Sub(ref)); d < bestDiff {
			best = cand
			bestDiff = d
		}
	}
	return best
}

// absDuration returns the non-negative magnitude of d.
func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// fileExists reports whether p exists and is a non-directory file.
func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
