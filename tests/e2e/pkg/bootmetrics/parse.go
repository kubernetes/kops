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

package bootmetrics

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/kops/pkg/dump"
	"sigs.k8s.io/yaml"
)

const maxScannerLineBytes = 4 * 1024 * 1024

var (
	// klog prefix: "I1211 22:39:07.865201 ..."
	klogTimestampRe = regexp.MustCompile(`^[IWEF](\d{2})(\d{2})\s+(\d{2}:\d{2}:\d{2}\.\d+)`)
	// cloud-init banner: "Cloud-init v. 26.2... running 'modules:final' at Fri, 11 Dec 2026 22:41:52 +0000."
	cloudInitFinalRe = regexp.MustCompile(`running 'modules:final' at ([^.]+)\.`)
)

type nodeBuilder struct {
	name          string
	instanceGroup string
	role          string
	machineType   string
	ready         bool
	events        map[EventName]Event
}

func newNodeBuilder(name string) *nodeBuilder {
	return &nodeBuilder{
		name:   name,
		events: make(map[EventName]Event),
	}
}

func (b *nodeBuilder) setEvent(name EventName, ts time.Time, source string) {
	if ts.IsZero() {
		return
	}
	b.events[name] = Event{
		Name:      name,
		Timestamp: ts.UTC(),
		Source:    source,
	}
}

func (b *nodeBuilder) setEventIfEarlier(name EventName, ts time.Time, source string) {
	if ts.IsZero() {
		return
	}
	ts = ts.UTC()
	if existing, ok := b.events[name]; !ok || ts.Before(existing.Timestamp) {
		b.events[name] = Event{
			Name:      name,
			Timestamp: ts,
			Source:    source,
		}
	}
}

func (b *nodeBuilder) setEventIfMissing(name EventName, ts time.Time, source string) {
	if ts.IsZero() {
		return
	}
	if _, ok := b.events[name]; !ok {
		b.setEvent(name, ts, source)
	}
}

func (b *nodeBuilder) refTime() time.Time {
	for _, key := range []EventName{EventInstanceCreated, EventNodeRegistered, EventNodeReady, EventInstanceStarted} {
		if ev, ok := b.events[key]; ok && !ev.Timestamp.IsZero() {
			return ev.Timestamp
		}
	}
	return time.Now().UTC()
}

// toolboxDumpPartial decodes only the fields needed from toolbox-dump.yaml so we avoid
// coupling to every cloud provider's full resource schema.
type toolboxDumpPartial struct {
	Instances []struct {
		Name  string   `json:"name"`
		Roles []string `json:"roles"`
	} `json:"instances"`
	Resources []struct {
		// GCE compute#instance fields
		Kind               string `json:"kind"`
		Name               string `json:"name"`
		CreationTimestamp  string `json:"creationTimestamp"`
		LastStartTimestamp string `json:"lastStartTimestamp"`

		// AWS resource fields
		ID   string          `json:"id"`
		Type string          `json:"type"`
		Raw  json.RawMessage `json:"raw"`
	} `json:"resources"`
}

// Analyze inspects an artifacts directory produced by kops toolbox dump / kubetest2-kops
// and returns per-node boot events, derived phase durations, and aggregate metrics.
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
	for name, b := range builders {
		nodeDir := filepath.Join(artifactsDir, name)
		info, err := os.Stat(nodeDir)
		if err != nil || !info.IsDir() {
			continue
		}
		ref := b.refTime()
		if err := parseJournalLog(filepath.Join(nodeDir, "journal.log"), ref, b); err != nil {
			return nil, fmt.Errorf("parsing %s/journal.log: %w", name, err)
		}
		if _, ok := b.events[EventKernelBoot]; !ok {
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

func parseCloudInstanceGroups(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, dump.CloudInstanceGroupsFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var groups []dump.CloudInstanceGroupDump
	if err := yaml.Unmarshal(data, &groups); err != nil {
		return err
	}
	for _, g := range groups {
		for _, inst := range g.Instances {
			name := inst.Node
			if name == "" {
				name = instanceNameFromID(inst.ID)
			}
			if name == "" {
				continue
			}
			b := getOrCreate(name)
			if b.instanceGroup == "" {
				b.instanceGroup = g.InstanceGroup
			}
			if b.machineType == "" {
				b.machineType = inst.MachineType
			}
			if b.role == "" {
				b.role = normalizeRole(inst.Roles)
			}
			if !inst.CreationTimestamp.IsZero() {
				b.setEventIfEarlier(EventInstanceCreated, inst.CreationTimestamp, dump.CloudInstanceGroupsFileName)
			}
		}
	}
	return nil
}

func parseToolboxDump(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "toolbox-dump.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var td toolboxDumpPartial
	if err := yaml.Unmarshal(data, &td); err != nil {
		return err
	}
	for _, inst := range td.Instances {
		if inst.Name == "" {
			continue
		}
		b := getOrCreate(inst.Name)
		if b.role == "" {
			b.role = normalizeRole(inst.Roles)
		}
	}
	for _, r := range td.Resources {
		if r.Kind == "compute#instance" && r.Name != "" {
			b := getOrCreate(r.Name)
			if ts, ok := parseRFC3339(r.CreationTimestamp); ok {
				b.setEventIfMissing(EventInstanceCreated, ts, "toolbox-dump.yaml")
			}
			if ts, ok := parseRFC3339(r.LastStartTimestamp); ok {
				b.setEventIfMissing(EventInstanceStarted, ts, "toolbox-dump.yaml")
			}
		} else if len(r.Raw) > 0 && r.Raw[0] == '{' && r.ID != "" {
			var rawInst struct {
				LaunchTime string `json:"LaunchTime"`
			}
			if err := json.Unmarshal(r.Raw, &rawInst); err == nil && rawInst.LaunchTime != "" {
				b := getOrCreate(r.ID)
				if ts, ok := parseRFC3339(rawInst.LaunchTime); ok {
					b.setEventIfMissing(EventInstanceCreated, ts, "toolbox-dump.yaml")
				}
			}
		}
	}
	return nil
}

func parseK8sNodes(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "cluster-info", "nodes.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var nodeList corev1.NodeList
	if err := yaml.Unmarshal(data, &nodeList); err != nil {
		return err
	}
	for i := range nodeList.Items {
		n := &nodeList.Items[i]
		if n.Name == "" {
			continue
		}
		b := getOrCreate(n.Name)
		if ig := n.Labels["kops.k8s.io/instancegroup"]; ig != "" {
			b.instanceGroup = ig
		}
		if mt := n.Labels["node.kubernetes.io/instance-type"]; mt != "" {
			b.machineType = mt
		}
		if role := roleFromNodeLabels(n.Labels); role != "" {
			b.role = role
		}
		if !n.CreationTimestamp.IsZero() {
			b.setEvent(EventNodeRegistered, n.CreationTimestamp.Time, "cluster-info/nodes.yaml")
		}
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue && !cond.LastTransitionTime.IsZero() {
				b.ready = true
				b.setEventIfEarlier(EventNodeReady, cond.LastTransitionTime.Time, "cluster-info/nodes.yaml")
			}
			if cond.Type == corev1.NodeNetworkUnavailable && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
				b.setEventIfEarlier(EventNetworkReady, cond.LastTransitionTime.Time, "cluster-info/nodes.yaml")
			}
		}
	}
	return nil
}

func parseK8sNodeEvents(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "cluster-info", "default", "events.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var eventList corev1.EventList
	if err := yaml.Unmarshal(data, &eventList); err != nil {
		return err
	}
	for i := range eventList.Items {
		ev := &eventList.Items[i]
		if ev.InvolvedObject.Kind != "Node" || ev.InvolvedObject.Name == "" {
			continue
		}
		ts := eventTimestamp(ev)
		if ts.IsZero() {
			continue
		}
		b := getOrCreate(ev.InvolvedObject.Name)
		switch ev.Reason {
		case "NodeReady":
			// Prefer the earliest NodeReady event in case the node flapped Ready later during e2e.
			b.ready = true
			b.setEventIfEarlier(EventNodeReady, ts, "cluster-info/default/events.yaml")
		case "Starting":
			if strings.Contains(ev.Message, "Starting kubelet") {
				b.setEventIfMissing(EventKubeletStarted, ts, "cluster-info/default/events.yaml")
			}
		}
	}
	return nil
}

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

func parseJournalLog(filePath string, ref time.Time, b *nodeBuilder) error {
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineBytes)

	var seenKernelBoot bool
	for scanner.Scan() {
		line := scanner.Text()
		ts, rest, ok := parseJournalLine(line, ref)
		if !ok {
			continue
		}
		if !seenKernelBoot {
			b.setEventIfMissing(EventKernelBoot, ts, "journal.log")
			seenKernelBoot = true
		}

		// Fast substring filters avoid unnecessary work across multi-megabyte journals.
		if strings.Contains(rest, "network-online.target") && strings.Contains(rest, "Reached target") {
			b.setEventIfEarlier(EventNetworkOnline, ts, "journal.log")
		} else if strings.Contains(rest, "== nodeup node config starting ==") {
			b.setEventIfEarlier(EventStartupScriptStart, ts, "journal.log")
		} else if strings.Contains(rest, "kops-configuration.service") {
			if strings.Contains(rest, "Starting kops-configuration.service") {
				b.setEventIfEarlier(EventNodeupStart, ts, "journal.log")
			} else if strings.Contains(rest, "Finished kops-configuration.service") {
				b.setEventIfEarlier(EventNodeupFinished, ts, "journal.log")
			}
		} else if strings.Contains(rest, "containerd.service") && strings.Contains(rest, "Started containerd.service") {
			b.setEventIfEarlier(EventContainerdStarted, ts, "journal.log")
		} else if strings.Contains(rest, "kubelet.service") && strings.Contains(rest, "Started kubelet.service") {
			b.setEventIfEarlier(EventKubeletStarted, ts, "journal.log")
		} else if strings.Contains(rest, "nodeup[") && (strings.Contains(rest, `Downloading "`) || strings.Contains(rest, `Executing task "`) || strings.Contains(rest, `Building SecretStore`)) {
			b.setEventIfEarlier(EventNodeupConfigReady, ts, "journal.log")
		}
	}
	return scanner.Err()
}

func parseKernLog(filePath string, ref time.Time, b *nodeBuilder) error {
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineBytes)
	for scanner.Scan() {
		if ts, _, ok := parseJournalLine(scanner.Text(), ref); ok {
			b.setEventIfMissing(EventKernelBoot, ts, "kern.log")
			return nil
		}
	}
	return scanner.Err()
}

func parseCloudInitOutput(filePath string, ref time.Time, b *nodeBuilder) error {
	if _, ok := b.events[EventStartupScriptStart]; ok {
		return nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineBytes)
	var modulesFinalTS time.Time
	for scanner.Scan() {
		line := scanner.Text()
		if m := cloudInitFinalRe.FindStringSubmatch(line); len(m) == 2 {
			if ts, err := time.Parse(time.RFC1123Z, strings.TrimSpace(m[1])); err == nil {
				modulesFinalTS = ts.UTC()
			}
		}
		if strings.Contains(line, "== nodeup node config starting ==") && !modulesFinalTS.IsZero() {
			b.setEventIfMissing(EventStartupScriptStart, modulesFinalTS, "cloud-init-output.log")
			return nil
		}
		if _, ok := parseKlogTimestamp(line, ref); ok && !modulesFinalTS.IsZero() {
			b.setEventIfMissing(EventStartupScriptStart, modulesFinalTS, "cloud-init-output.log")
			return nil
		}
	}
	return scanner.Err()
}

func parseKopsConfigurationLog(filePath string, ref time.Time, b *nodeBuilder) error {
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxScannerLineBytes)

	var lastKlogTS time.Time
	for scanner.Scan() {
		line := scanner.Text()
		ts, hasTS := parseKlogTimestamp(line, ref)
		if hasTS {
			lastKlogTS = ts
			b.setEventIfEarlier(EventNodeupStart, ts, "kops-configuration.log")

			// Once nodeup downloads assets or starts executing tasks, it has obtained its
			// NodeupConfig (whether from state store on control plane or kops-controller on workers).
			if strings.Contains(line, `Downloading "`) || strings.Contains(line, `Executing task "`) || strings.Contains(line, `Building SecretStore`) {
				b.setEventIfEarlier(EventNodeupConfigReady, ts, "kops-configuration.log")
			}
			if strings.Contains(line, `Restarting service "kubelet.service"`) {
				b.setEventIfEarlier(EventKubeletStarted, ts, "kops-configuration.log")
			}
		} else if (line == "success" || strings.Contains(line, "Finished kops-configuration.service")) && !lastKlogTS.IsZero() {
			b.setEventIfMissing(EventNodeupFinished, lastKlogTS, "kops-configuration.log")
		}
	}
	return scanner.Err()
}

// parseJournalLine extracts the timestamp and remaining message from a journalctl line
// in either short-precise ("Dec 11 22:38:41.924119 ...") or short-iso-precise format.
func parseJournalLine(line string, ref time.Time) (time.Time, string, bool) {
	if len(line) < 20 {
		return time.Time{}, "", false
	}

	// ISO-8601 format: "2026-12-11T22:38:41.924119+0000 host ..." or "...Z host ..."
	if line[0] >= '0' && line[0] <= '9' {
		idx := strings.IndexByte(line, ' ')
		if idx <= 0 {
			return time.Time{}, "", false
		}
		raw := line[:idx]
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999-0700", "2006-01-02T15:04:05-0700"} {
			if ts, err := time.Parse(layout, raw); err == nil {
				return ts.UTC(), line[idx+1:], true
			}
		}
		return time.Time{}, "", false
	}

	// short-precise: "Dec 11 22:38:41.924119 host ..." (length 22)
	// short:         "Dec 11 22:38:41 host ..."        (length 15)
	if len(line) >= 23 && line[22] == ' ' {
		if ts, err := time.Parse(time.StampMicro, line[:22]); err == nil {
			return resolveYear(ts, ref), line[23:], true
		}
	}
	if len(line) >= 16 && line[15] == ' ' {
		if ts, err := time.Parse(time.Stamp, line[:15]); err == nil {
			return resolveYear(ts, ref), line[16:], true
		}
	}
	return time.Time{}, "", false
}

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

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func parseRFC3339(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

func eventTimestamp(ev *corev1.Event) time.Time {
	if !ev.FirstTimestamp.IsZero() {
		return ev.FirstTimestamp.Time.UTC()
	}
	if !ev.EventTime.IsZero() {
		return ev.EventTime.Time.UTC()
	}
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time.UTC()
	}
	return time.Time{}
}

func instanceNameFromID(id string) string {
	if id == "" {
		return ""
	}
	if strings.Contains(id, "/") {
		return path.Base(id)
	}
	return id
}

func normalizeRole(roles []string) string {
	for _, r := range roles {
		switch strings.ToLower(r) {
		case "control-plane", "master", "api-server", "apiserver":
			return "control-plane"
		case "bastion":
			return "bastion"
		}
	}
	if len(roles) > 0 {
		return "node"
	}
	return ""
}

func roleFromNodeLabels(labels map[string]string) string {
	for _, k := range []string{
		"node-role.kubernetes.io/control-plane",
		"node-role.kubernetes.io/master",
		"node-role.kubernetes.io/api-server",
	} {
		if _, ok := labels[k]; ok {
			return "control-plane"
		}
	}
	if _, ok := labels["node-role.kubernetes.io/bastion"]; ok {
		return "bastion"
	}
	if len(labels) > 0 {
		return "node"
	}
	return ""
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func roundMillis(d time.Duration) float64 {
	return math.Round(d.Seconds()*1000) / 1000
}

func computeDuration(events map[EventName]Event, start, end EventName) (float64, bool) {
	s, okS := events[start]
	e, okE := events[end]
	if !okS || !okE {
		return 0, false
	}
	d := e.Timestamp.Sub(s.Timestamp)
	// Kubernetes metav1.Time truncates to whole seconds, so a sub-second event
	// immediately followed by a Node API write can appear up to 1s earlier.
	if d < 0 && d >= -time.Second {
		d = 0
	}
	if d < 0 {
		return 0, false
	}
	return roundMillis(d), true
}

func buildReport(builders map[string]*nodeBuilder) *Report {
	names := make([]string, 0, len(builders))
	for name := range builders {
		names = append(names, name)
	}
	sort.Strings(names)

	durationPairs := []struct {
		metric string
		start  EventName
		end    EventName
	}{
		{MetricInstanceToReady, EventInstanceCreated, EventNodeReady},
		{MetricInstanceToNetworkReady, EventInstanceCreated, EventNetworkReady},
		{MetricInstanceToKernelBoot, EventInstanceCreated, EventKernelBoot},
		{MetricKernelToNetworkOnline, EventKernelBoot, EventNetworkOnline},
		{MetricKernelToStartupScript, EventKernelBoot, EventStartupScriptStart},
		{MetricStartupScriptToNodeup, EventStartupScriptStart, EventNodeupStart},
		{MetricNodeupConfigWait, EventNodeupStart, EventNodeupConfigReady},
		{MetricNodeupApply, EventNodeupConfigReady, EventKubeletStarted},
		{MetricNodeupTotal, EventNodeupStart, EventNodeupFinished},
		{MetricKubeletToRegistered, EventKubeletStarted, EventNodeRegistered},
		{MetricRegisteredToReady, EventNodeRegistered, EventNodeReady},
		{MetricKernelToReady, EventKernelBoot, EventNodeReady},
	}

	report := &Report{
		Nodes: make([]NodeMetrics, 0, len(names)),
	}

	// Collect values per role bucket ("all", "control-plane", "node", ...) for aggregation.
	buckets := make(map[string]map[string][]float64)
	addSample := func(bucket, metric string, val float64) {
		if buckets[bucket] == nil {
			buckets[bucket] = make(map[string][]float64)
		}
		buckets[bucket][metric] = append(buckets[bucket][metric], val)
	}

	for _, name := range names {
		b := builders[name]
		events := make([]Event, 0, len(b.events))
		for _, ev := range b.events {
			events = append(events, ev)
		}
		sort.Slice(events, func(i, j int) bool {
			if !events[i].Timestamp.Equal(events[j].Timestamp) {
				return events[i].Timestamp.Before(events[j].Timestamp)
			}
			return events[i].Name < events[j].Name
		})

		durations := make(map[string]float64)
		for _, pair := range durationPairs {
			if val, ok := computeDuration(b.events, pair.start, pair.end); ok {
				durations[pair.metric] = val
				addSample("all", pair.metric, val)
				if b.role != "" {
					addSample(b.role, pair.metric, val)
				}
			}
		}

		report.Nodes = append(report.Nodes, NodeMetrics{
			Name:          b.name,
			InstanceGroup: b.instanceGroup,
			Role:          b.role,
			MachineType:   b.machineType,
			Ready:         b.ready,
			Events:        events,
			Durations:     durations,
		})
	}

	if len(buckets) > 0 {
		report.Summary = make(map[string]map[string]MetricSummary, len(buckets))
		for bucket, metrics := range buckets {
			report.Summary[bucket] = make(map[string]MetricSummary, len(metrics))
			for metric, vals := range metrics {
				report.Summary[bucket][metric] = summarize(vals)
			}
		}
	}

	return report
}

func summarize(vals []float64) MetricSummary {
	sorted := make([]float64, len(vals))
	copy(sorted, vals)
	sort.Float64s(sorted)

	n := len(sorted)
	var p50 float64
	if n%2 == 1 {
		p50 = sorted[n/2]
	} else {
		p50 = math.Round(((sorted[n/2-1]+sorted[n/2])/2)*1000) / 1000
	}
	return MetricSummary{
		Count:      n,
		MinSeconds: sorted[0],
		P50Seconds: p50,
		MaxSeconds: sorted[n-1],
	}
}
