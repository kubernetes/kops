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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"unicode/utf8"
)

func readSummary(t *testing.T, dir string) summary {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", SummaryFileName, err)
	}
	if !utf8.Valid(data) {
		t.Fatalf("%s is not valid UTF-8", SummaryFileName)
	}
	var s summary
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("unmarshaling %s: %v\n%s", SummaryFileName, err, data)
	}
	if s.SchemaVersion != summarySchemaVersion {
		t.Fatalf("schemaVersion = %d, want %d", s.SchemaVersion, summarySchemaVersion)
	}
	return s
}

func TestSummaryConcurrentAndReusedDirectory(t *testing.T) {
	dir := t.TempDir()
	summaryPath := filepath.Join(dir, SummaryFileName)
	if err := os.WriteFile(summaryPath, []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var firstRun string
	for run := range 2 {
		a, err := NewArtifacts(dir)
		if err != nil {
			t.Fatalf("NewArtifacts() unexpected error: %v", err)
		}
		if _, err := os.Stat(summaryPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale %s still present after NewArtifacts: stat err = %v", SummaryFileName, err)
		}

		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				for j := range 50 {
					n := i*50 + j
					if run == 1 {
						n = 599 - n
					}
					id := fmt.Sprintf("vm-%03d", n)
					a.addNode(nodeSummary{Name: id, Status: "partial", Directory: id})
					a.addResources("one", "pods", 2)
					a.addPod(podSummary{Name: id, LogDirectory: "cluster-info/one/" + id, Restarts: 1})
				}
				a.RecordError(fmt.Errorf("\x1b[31mfailed\x1b[0m Authorization: Bearer secret-%d", i))
				if _, err := a.writeLog(fmt.Sprintf("vm-%03d/kern.log", i), strings.NewReader("useful")); err != nil {
					t.Errorf("writeLog() unexpected error: %v", err)
				}
			})
		}
		wg.Wait()

		a.addResources("", "namespaces", 3)
		if err := a.Close(); err != nil {
			t.Fatalf("Close() unexpected error: %v", err)
		}
		// Calling Close a second time must be a safe no-op.
		if err := a.Close(); err != nil {
			t.Fatalf("second Close() unexpected error: %v", err)
		}

		s := readSummary(t, dir)
		if !s.Truncated {
			t.Error("Truncated = false, want true")
		}
		if len(s.Nodes) != maxSummaryNodes {
			t.Errorf("len(Nodes) = %d, want %d", len(s.Nodes), maxSummaryNodes)
		}
		if s.NodeCounts["partial"] != 600 {
			t.Errorf("NodeCounts[partial] = %d, want 600", s.NodeCounts["partial"])
		}
		if len(s.Kubernetes.UnhealthyPods) != maxSummaryDetails {
			t.Errorf("len(UnhealthyPods) = %d, want %d", len(s.Kubernetes.UnhealthyPods), maxSummaryDetails)
		}
		if s.Kubernetes.Namespaces != 3 || s.Kubernetes.Resources["pods"] != 1200 || s.Kubernetes.Objects != 1203 {
			t.Errorf("unexpected kubernetes counts: %+v", s.Kubernetes)
		}
		if len(s.Artifacts) != 12 || !slices.IsSorted(s.Artifacts) {
			t.Errorf("unexpected artifacts inventory: %v", s.Artifacts)
		}
		if wantErrs := []string{"failed Authorization: [REDACTED]"}; !slices.Equal(s.Errors, wantErrs) {
			t.Errorf("Errors = %v, want %v", s.Errors, wantErrs)
		}

		raw, err := os.ReadFile(summaryPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "\n  \"schemaVersion\": 1") {
			t.Errorf("expected human/LLM-readable indented JSON, got:\n%s", raw)
		}
		if run == 0 {
			firstRun = string(raw)
		} else if firstRun != string(raw) {
			t.Fatal("summary output was non-deterministic across different worker completion orders")
		}
	}

	// Reusing the directory for an empty run must not retain prior summary data.
	a, err := NewArtifacts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	s := readSummary(t, dir)
	if len(s.Artifacts) != 0 || len(s.Errors) != 0 || len(s.Nodes) != 0 {
		t.Fatalf("stale results carried into fresh run: %+v", s)
	}
}

func TestArtifactSafety(t *testing.T) {
	a, dir := nodeArtifacts(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	unsafePaths := []string{
		"", ".", "../escape", "node/a/../../escape", "/absolute",
		`C:\escape`, "a//b", "name\x1b", "bad\x00", "link/escaped",
	}
	for _, name := range unsafePaths {
		if wrote, err := a.writeLog(name, strings.NewReader("data")); err == nil || wrote {
			t.Errorf("writeLog(%q) = (wrote=%t, err=%v), want rejection", name, wrote, err)
		}
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatalf("symlink traversal wrote outside root: files=%v err=%v", files, err)
	}

	// Failed structured write must not clobber an existing file.
	if _, err := a.writeLog("node/log", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("interrupted")
	err := a.writeFile("node/log", func(w io.Writer) error {
		_, _ = io.WriteString(w, "truncated")
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("writeFile() err = %v, want %v", err, failure)
	}
	checkNodeFile(t, dir, "node/log", "original")

	// Compressed and binary logs must be preserved byte-for-byte.
	binaryCases := []struct {
		name string
		data string
	}{
		{name: "log.gz", data: "\x00\xff\x1b[31m"},
		{name: "log.bin", data: "\x00\xff\x1b[31m"},
		{name: "rotation.1", data: "\x1f\x8b\x00\xff\x1b[31m"},
		{name: "rotation.zst", data: "\x28\xb5\x2f\xfd\x00\x01"},
	}
	for _, tc := range binaryCases {
		if _, err := a.writeLog("node/"+tc.name, strings.NewReader(tc.data)); err != nil {
			t.Fatalf("writeLog(%s) unexpected error: %v", tc.name, err)
		}
		checkNodeFile(t, dir, "node/"+tc.name, tc.data)
	}

	// Partial text logs are retained only if sanitized output is non-empty.
	for _, data := range []string{"", "\x1b[1m\x00", "ok", "useful content\n"} {
		wrote, err := a.writeLog("node/partial", io.MultiReader(strings.NewReader(data), iotest.ErrReader(failure)))
		wantWrote := sanitizeText(data) != ""
		if !errors.Is(err, failure) || wrote != wantWrote {
			t.Fatalf("writeLog(partial %q) = (wrote=%t, err=%v), want (wrote=%t, err=%v)", data, wrote, err, wantWrote, failure)
		}
		if wrote {
			checkNodeFile(t, dir, "node/partial", data)
		}
	}

	if files, err := os.ReadDir(filepath.Join(dir, "node")); err != nil || len(files) != 6 {
		t.Fatalf("node dir entries = %v (err=%v), want 6 files with no leftover temp files", files, err)
	}
}

func TestSummaryErrorBound(t *testing.T) {
	a, dir := nodeArtifacts(t)
	err := fmt.Errorf("failure <tag>: %s: %w", strings.Repeat("界", 2000), os.ErrNotExist)
	a.RecordError(errors.Join(err, err))
	if err := a.writeSummary(); err != nil {
		t.Fatal(err)
	}

	s := readSummary(t, dir)
	if len(s.Errors) != 1 {
		t.Fatalf("len(Errors) = %d, want 1", len(s.Errors))
	}
	got := s.Errors[0]
	if len(got) > maxSummaryMessage || !strings.HasSuffix(got, "...") || strings.ContainsRune(got, utf8.RuneError) {
		t.Errorf("unexpected bounded error: %q", got)
	}
	if !strings.Contains(got, "<tag>") {
		t.Errorf("summary JSON HTML-escaped angle brackets: %q", got)
	}
	if !errors.Is(SanitizedError(err), os.ErrNotExist) {
		t.Error("SanitizedError() lost underlying error cause")
	}
}
