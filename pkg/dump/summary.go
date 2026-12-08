/*
Copyright The Kubernetes Authors.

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
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"k8s.io/kops/pkg/cloudinstances"
)

// DumpSummaryFileName is the compact top-level index/summary written for LLMs,
// AI coding agents, and human operators to triage a cluster dump in one read.
const DumpSummaryFileName = "dump-summary.json"

const (
	maxSummaryNodes         = 100
	maxSummaryUnhealthyPods = 100
	maxSummaryErrors        = 50
	maxSummaryArtifacts     = 80
)

// DumpSummary provides a bounded, deterministic overview of a cluster dump.
type DumpSummary struct {
	SchemaVersion       string                 `json:"schemaVersion"`
	CloudInstanceGroups []CloudGroupSummary    `json:"cloudInstanceGroups,omitempty"`
	Nodes               []NodeDumpSummary      `json:"nodes,omitempty"`
	Kubernetes          *KubernetesDumpSummary `json:"kubernetes,omitempty"`
	Errors              []string               `json:"errors,omitempty"`
	Artifacts           []ArtifactEntry        `json:"artifacts,omitempty"`
}

// CloudGroupSummary captures key instance group health and launch failures.
type CloudGroupSummary struct {
	Name          string                        `json:"name"`
	InstanceGroup string                        `json:"instanceGroup,omitempty"`
	MinSize       int                           `json:"minSize"`
	TargetSize    int                           `json:"targetSize"`
	MaxSize       int                           `json:"maxSize"`
	InstanceCount int                           `json:"instanceCount"`
	Failures      []cloudinstances.GroupFailure `json:"failures,omitempty"`
}

// NodeDumpSummary records the dump outcome for one node or unregistered instance.
type NodeDumpSummary struct {
	Name            string `json:"name"`
	InstanceID      string `json:"instanceId,omitempty"`
	Role            string `json:"role"`
	Status          string `json:"status"`
	ArtifactDir     string `json:"artifactDir,omitempty"`
	ConsoleCaptured bool   `json:"consoleCaptured,omitempty"`
	Error           string `json:"error,omitempty"`
}

// KubernetesDumpSummary records high-level Kubernetes resource and pod health signals.
type KubernetesDumpSummary struct {
	Namespaces         int               `json:"namespaces,omitempty"`
	ResourceFiles      int               `json:"resourceFiles,omitempty"`
	TotalPods          int               `json:"totalPods,omitempty"`
	UnhealthyPods      []PodIssueSummary `json:"unhealthyPods,omitempty"`
	UnhealthyTruncated int               `json:"unhealthyPodsTruncated,omitempty"`
}

// PodIssueSummary highlights a non-running, unready, or restarting pod and its log directory.
type PodIssueSummary struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Phase     string `json:"phase"`
	Restarts  int32  `json:"restarts,omitempty"`
	LogDir    string `json:"logDir,omitempty"`
}

// ArtifactEntry describes a top-level file or directory inside the dump directory.
type ArtifactEntry struct {
	Path      string `json:"path"`
	IsDir     bool   `json:"isDir,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
}

var summaryDirLocks sync.Map // map[string]*sync.Mutex

func summaryMutexForDir(dir string) *sync.Mutex {
	clean := filepath.Clean(dir)
	if v, ok := summaryDirLocks.Load(clean); ok {
		return v.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := summaryDirLocks.LoadOrStore(clean, mu)
	return actual.(*sync.Mutex)
}

// ResetDumpSummary removes any pre-existing dump-summary.json in artifactsDir so
// reusing an artifacts directory starts with a clean summary.
func ResetDumpSummary(artifactsDir string) {
	if artifactsDir == "" {
		return
	}
	mu := summaryMutexForDir(artifactsDir)
	mu.Lock()
	defer mu.Unlock()
	_ = os.Remove(filepath.Join(artifactsDir, DumpSummaryFileName))
}

// updateDumpSummary atomically reads, mutates, and rewrites <artifactsDir>/dump-summary.json.
func updateDumpSummary(artifactsDir string, mutate func(*DumpSummary)) {
	if artifactsDir == "" {
		return
	}
	mu := summaryMutexForDir(artifactsDir)
	mu.Lock()
	defer mu.Unlock()

	summaryPath := filepath.Join(artifactsDir, DumpSummaryFileName)
	var summary DumpSummary
	if existing, err := os.ReadFile(summaryPath); err == nil && len(existing) > 0 {
		_ = json.Unmarshal(existing, &summary)
	}
	summary.SchemaVersion = "v1"

	mutate(&summary)

	// Sanitize, deduplicate, and bound error strings so summary stays safe for LLMs.
	if len(summary.Errors) > 0 {
		cleaned := summary.Errors[:0]
		for _, e := range summary.Errors {
			if s := strings.TrimSpace(string(SanitizeBytes([]byte(e)))); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		sort.Strings(cleaned)
		cleaned = slices.Compact(cleaned)
		if len(cleaned) > maxSummaryErrors {
			cleaned = cleaned[:maxSummaryErrors]
		}
		summary.Errors = cleaned
	}
	for i := range summary.Nodes {
		if summary.Nodes[i].Error != "" {
			summary.Nodes[i].Error = strings.TrimSpace(string(SanitizeBytes([]byte(summary.Nodes[i].Error))))
		}
	}

	// Refresh top-level artifact inventory cheaply (single os.ReadDir, no recursive walk).
	summary.Artifacts = collectTopLevelArtifacts(artifactsDir)

	data, err := json.MarshalIndent(&summary, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')

	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(artifactsDir, ".dump-summary-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	_ = os.Chmod(tmpPath, 0o600)
	_ = os.Rename(tmpPath, summaryPath)
}

func collectTopLevelArtifacts(artifactsDir string) []ArtifactEntry {
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		return nil
	}
	out := make([]ArtifactEntry, 0, min(len(entries), maxSummaryArtifacts))
	for _, e := range entries {
		name := e.Name()
		if name == DumpSummaryFileName || len(name) > 0 && name[0] == '.' {
			continue
		}
		var sz int64
		if !e.IsDir() {
			if info, err := e.Info(); err == nil {
				sz = info.Size()
			}
		}
		out = append(out, ArtifactEntry{
			Path:      name,
			IsDir:     e.IsDir(),
			SizeBytes: sz,
		})
		if len(out) >= maxSummaryArtifacts {
			break
		}
	}
	return out
}
