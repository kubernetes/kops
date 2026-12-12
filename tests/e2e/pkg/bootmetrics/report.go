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
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"text/tabwriter"
)

const (
	// JSONFileName is the structured boot metrics artifact written to ${ARTIFACTS}.
	JSONFileName = "boot-metrics.json"
	// TextFileName is the human-readable boot metrics summary written to ${ARTIFACTS}.
	TextFileName = "boot-metrics.txt"
)

// AnalyzeAndWrite extracts boot metrics from artifactsDir and writes both
// boot-metrics.json and boot-metrics.txt into artifactsDir.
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

// WriteReport writes boot-metrics.json and boot-metrics.txt into artifactsDir.
func WriteReport(artifactsDir string, report *Report) error {
	jsonBytes, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling boot metrics json: %w", err)
	}
	jsonBytes = append(jsonBytes, '\n')
	if err := os.WriteFile(filepath.Join(artifactsDir, JSONFileName), jsonBytes, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", JSONFileName, err)
	}

	txt := FormatTable(report)
	if err := os.WriteFile(filepath.Join(artifactsDir, TextFileName), []byte(txt), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", TextFileName, err)
	}
	return nil
}

// FormatTable renders a concise aligned table of per-node boot timings and role aggregates.
func FormatTable(report *Report) string {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)

	fmt.Fprintln(tw, "NODE\tROLE\tTOTAL\tVM->KERN\tKERN->SCRIPT\tSCRIPT->NODEUP\tCFG_WAIT\tNODEUP_APPLY\tKUBELET->REG\tREG->READY\tNET_READY")
	for _, n := range report.Nodes {
		role := n.Role
		if role == "" {
			role = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			n.Name,
			role,
			fmtDur(n.Durations, MetricInstanceToReady),
			fmtDur(n.Durations, MetricInstanceToKernelBoot),
			fmtDur(n.Durations, MetricKernelToStartupScript),
			fmtDur(n.Durations, MetricStartupScriptToNodeup),
			fmtDur(n.Durations, MetricNodeupConfigWait),
			fmtDur(n.Durations, MetricNodeupApply),
			fmtDur(n.Durations, MetricKubeletToRegistered),
			fmtDur(n.Durations, MetricRegisteredToReady),
			fmtDur(n.Durations, MetricInstanceToNetworkReady),
		)
	}
	_ = tw.Flush()

	if len(report.Summary) > 0 {
		fmt.Fprintln(&buf)
		tw2 := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw2, "ROLE\tMETRIC\tCOUNT\tMIN\tP50\tMAX")

		roles := orderedRoles(report.Summary)
		metricsOrder := []string{
			MetricInstanceToReady,
			MetricInstanceToNetworkReady,
			MetricInstanceToKernelBoot,
			MetricKernelToStartupScript,
			MetricStartupScriptToNodeup,
			MetricNodeupConfigWait,
			MetricNodeupApply,
			MetricKubeletToRegistered,
			MetricRegisteredToReady,
			MetricKernelToReady,
		}
		for _, role := range roles {
			m := report.Summary[role]
			for _, metric := range metricsOrder {
				s, ok := m[metric]
				if !ok {
					continue
				}
				fmt.Fprintf(tw2, "%s\t%s\t%d\t%.1fs\t%.1fs\t%.1fs\n",
					role, metric, s.Count, s.MinSeconds, s.P50Seconds, s.MaxSeconds)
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

func fmtDur(m map[string]float64, key string) string {
	v, ok := m[key]
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%.1fs", v)
}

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
