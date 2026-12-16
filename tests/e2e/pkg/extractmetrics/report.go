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
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	// JSONFileName is the structured metrics artifact written to ${ARTIFACTS}.
	JSONFileName = "metrics.json"
	// TextFileName is the human-readable metrics summary written to ${ARTIFACTS}.
	TextFileName = "metrics.txt"
)

// metricSpec defines a derived duration metric, its start and end events,
// and how it is displayed in the per-node and role summary tables.
type metricSpec struct {
	name        string
	start       EventName
	end         EventName
	tableHeader string // if non-empty, included as a column in the per-node table
	inSummary   bool   // if true, included in the role summary table
}

// metricsOrder defines the canonical ordering of duration metrics across
// computation, per-node tables, and role summary tables.
var metricsOrder = []metricSpec{
	{name: MetricInstanceToReady, start: EventInstanceCreated, end: EventNodeReady, tableHeader: "TOTAL", inSummary: true},
	{name: MetricInstanceToKernelBoot, start: EventInstanceCreated, end: EventKernelBoot, tableHeader: "VM->KERN", inSummary: true},
	{name: MetricKernelToNetworkOnline, start: EventKernelBoot, end: EventNetworkOnline},
	{name: MetricKernelToStartupScript, start: EventKernelBoot, end: EventStartupScriptStart, tableHeader: "KERN->SCRIPT", inSummary: true},
	{name: MetricStartupScriptToNodeup, start: EventStartupScriptStart, end: EventNodeupStart, tableHeader: "SCRIPT->NODEUP", inSummary: true},
	{name: MetricNodeupConfigWait, start: EventNodeupStart, end: EventNodeupConfigReady, tableHeader: "CFG_WAIT", inSummary: true},
	{name: MetricNodeupApply, start: EventNodeupConfigReady, end: EventKubeletStarted, tableHeader: "NODEUP_APPLY", inSummary: true},
	{name: MetricNodeupTotal, start: EventNodeupStart, end: EventNodeupFinished},
	{name: MetricKubeletToRegistered, start: EventKubeletStarted, end: EventNodeRegistered, tableHeader: "KUBELET->REG", inSummary: true},
	{name: MetricRegisteredToReady, start: EventNodeRegistered, end: EventNodeReady, tableHeader: "REG->READY", inSummary: true},
	{name: MetricInstanceToNetworkReady, start: EventInstanceCreated, end: EventNetworkReady, tableHeader: "NET_READY", inSummary: true},
	{name: MetricKernelToReady, start: EventKernelBoot, end: EventNodeReady, inSummary: true},
}

// AnalyzeAndWrite extracts metrics from artifactsDir and writes both
// metrics.json and metrics.txt into artifactsDir.
func AnalyzeAndWrite(artifactsDir string) (*Report, error) {
	report, err := Analyze(artifactsDir)
	if err != nil {
		return nil, err
	}
	if err := WriteReport(artifactsDir, report); err != nil {
		return nil, err
	}
	return report, nil
}

// WriteReport writes metrics.json and metrics.txt into artifactsDir.
func WriteReport(artifactsDir string, report *Report) error {
	jsonBytes, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling metrics json: %w", err)
	}
	jsonBytes = append(jsonBytes, '\n')
	if err := os.WriteFile(filepath.Join(artifactsDir, JSONFileName), jsonBytes, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", JSONFileName, err)
	}

	txt := FormatTable(report)
	if err := os.WriteFile(filepath.Join(artifactsDir, TextFileName), []byte(txt), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", TextFileName, err)
	}
	return nil
}

// FormatTable renders a concise aligned table of per-node timings and role aggregates.
func FormatTable(report *Report) string {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)

	headers := []string{"NODE", "ROLE"}
	for _, spec := range metricsOrder {
		if spec.tableHeader != "" {
			headers = append(headers, spec.tableHeader)
		}
	}
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	for _, n := range report.Nodes {
		role := n.Role
		if role == "" {
			role = "-"
		}
		cols := make([]string, 0, len(headers))
		cols = append(cols, n.Name, role)
		for _, spec := range metricsOrder {
			if spec.tableHeader != "" {
				cols = append(cols, formatDuration(n.Durations, spec.name))
			}
		}
		fmt.Fprintln(tw, strings.Join(cols, "\t"))
	}
	_ = tw.Flush()

	if len(report.Summary) > 0 {
		fmt.Fprintln(&buf)
		tw2 := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw2, "ROLE\tMETRIC\tCOUNT\tMIN\tP50\tMAX")

		roles := orderedRoles(report.Summary)
		for _, role := range roles {
			m := report.Summary[role]
			for _, spec := range metricsOrder {
				if !spec.inSummary {
					continue
				}
				s, ok := m[spec.name]
				if !ok {
					continue
				}
				fmt.Fprintf(tw2, "%s\t%s\t%d\t%.1fs\t%.1fs\t%.1fs\n",
					role, spec.name, s.Count, s.MinSeconds, s.P50Seconds, s.MaxSeconds)
			}
		}
		_ = tw2.Flush()
	}

	return buf.String()
}

// FormatEvents renders the raw ordered timeline of extracted events per node.
func FormatEvents(report *Report) string {
	var buf bytes.Buffer
	for i, n := range report.Nodes {
		if i > 0 {
			fmt.Fprintln(&buf)
		}
		fmt.Fprintf(&buf, "=== %s (role=%s, ig=%s, ready=%v) ===\n", n.Name, n.Role, n.InstanceGroup, n.Ready)
		tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		var t0, prev int64
		for j, ev := range n.Events {
			ts := ev.Timestamp.UnixNano()
			if j == 0 {
				t0 = ts
				prev = ts
			}
			sinceStart := float64(ts-t0) / 1e9
			delta := float64(ts-prev) / 1e9
			fmt.Fprintf(tw, "  %s\t+%6.1fs\t(+%5.1fs)\t%s\t[%s]\n",
				ev.Timestamp.Format("2006-01-02T15:04:05.000Z"),
				sinceStart,
				delta,
				ev.Name,
				ev.Source,
			)
			prev = ts
		}
		_ = tw.Flush()
	}
	return buf.String()
}

// buildReport assembles sorted per-node metrics, phase durations, and per-role summary statistics from collected node builders.
func buildReport(builders map[string]*nodeBuilder) *Report {
	names := make([]string, 0, len(builders))
	for name, b := range builders {
		// Report only nodes that registered and became Ready.
		if !b.hasEvent(EventNodeRegistered) || !b.hasEvent(EventNodeReady) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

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
		events := make([]Event, len(b.events))
		copy(events, b.events)
		sort.Slice(events, func(i, j int) bool {
			if !events[i].Timestamp.Equal(events[j].Timestamp) {
				return events[i].Timestamp.Before(events[j].Timestamp)
			}
			if events[i].Name != events[j].Name {
				return events[i].Name < events[j].Name
			}
			return events[i].Source < events[j].Source
		})

		// Use the earliest occurrence of each event name when computing phase durations.
		firstEvents := make(map[EventName]Event, len(events))
		for _, ev := range events {
			if _, ok := firstEvents[ev.Name]; !ok {
				firstEvents[ev.Name] = ev
			}
		}

		durations := make(map[string]float64)
		for _, spec := range metricsOrder {
			if val, ok := computeDuration(firstEvents, spec.start, spec.end); ok {
				durations[spec.name] = val
				addSample("all", spec.name, val)
				if b.role != "" {
					addSample(b.role, spec.name, val)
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

// roundMillis converts d to seconds rounded to millisecond precision.
func roundMillis(d time.Duration) float64 {
	return math.Round(d.Seconds()*1000) / 1000
}

// computeDuration returns the elapsed seconds between start and end events, clamping sub-second Kubernetes timestamp truncation to zero.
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

// summarize computes count, min, p50 (median), and max seconds for a non-empty slice of duration samples.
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

// formatDuration formats a duration metric from m in seconds, or returns "-" if missing.
func formatDuration(m map[string]float64, key string) string {
	v, ok := m[key]
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.1fs", v)
}

// orderedRoles returns summary role keys in display order ("control-plane", "node", "all", then any extras sorted alphabetically).
func orderedRoles(summary map[string]map[string]MetricSummary) []string {
	preferred := []string{"control-plane", "node", "all"}
	seen := make(map[string]bool, len(preferred))
	var out []string
	for _, r := range preferred {
		if _, ok := summary[r]; ok {
			out = append(out, r)
			seen[r] = true
		}
	}
	var extra []string
	for r := range summary {
		if !seen[r] {
			extra = append(extra, r)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}
