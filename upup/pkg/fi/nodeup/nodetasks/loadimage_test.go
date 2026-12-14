/*
Copyright 2019 The Kubernetes Authors.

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

package nodetasks

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/local"
)

func TestLoadImageTask_Deps(t *testing.T) {
	l := &LoadImageTask{}

	tasks := make(map[string]fi.NodeupTask)
	tasks["LoadImageTask1"] = &LoadImageTask{}
	tasks["FileTask1"] = &File{}
	tasks["ServiceDocker"] = &Service{Name: "docker.service"}
	tasks["Service2"] = &Service{Name: "two.service"}

	deps := l.GetDependencies(tasks)
	expected := []fi.NodeupTask{tasks["ServiceDocker"]}
	if !reflect.DeepEqual(expected, deps) {
		t.Fatalf("unexpected deps.  expected=%v, actual=%v", expected, deps)
	}
}

func TestMaybeGzipReaderRejectsCorruptGzip(t *testing.T) {
	// Bytes start with the gzip magic but don't form a valid header.
	corrupt := bytes.NewReader([]byte{0x1f, 0x8b, 0x08, 0x00})
	if _, err := maybeGzipReader(corrupt); err == nil {
		t.Fatalf("maybeGzipReader() expected error for truncated gzip header")
	}
}

func TestMaybeGzipReaderPassesThroughUncompressed(t *testing.T) {
	body := []byte("plain tar bytes")
	r, err := maybeGzipReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("maybeGzipReader() error = %v", err)
	}
	defer r.Close()
	got := make([]byte, len(body))
	if _, err := r.Read(got); err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("maybeGzipReader() body = %q, expected %q", got, body)
	}

	// Sanity: round-trip through gzip works too.
	var compressed bytes.Buffer
	gw := gzip.NewWriter(&compressed)
	_, _ = gw.Write(body)
	_ = gw.Close()
	r2, err := maybeGzipReader(bytes.NewReader(compressed.Bytes()))
	if err != nil {
		t.Fatalf("maybeGzipReader(gzip) error = %v", err)
	}
	defer r2.Close()
	got2, err := io.ReadAll(r2)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(got2, body) {
		t.Fatalf("maybeGzipReader(gzip) body = %q, expected %q", got2, body)
	}
}

// fakeCtr stands in for a containerd that is still starting: "ctr version" fails twice before
// it succeeds. It records every invocation in $CTR_DIR/calls.
const fakeCtr = `#!/bin/sh
echo "$*" >> "$CTR_DIR/calls"
case "$1" in
version)
	echo probe >> "$CTR_DIR/probes"
	[ "$(wc -l < "$CTR_DIR/probes")" -ge 3 ]
	;;
*)
	cat > /dev/null
	;;
esac
`

func TestLoadImageTask_WaitsForContainerd(t *testing.T) {
	ctrDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctrDir, "ctr"), []byte(fakeCtr), 0o755); err != nil { //nolint:gosec // The fake ctr must be executable.
		t.Fatalf("writing fake ctr: %v", err)
	}
	t.Setenv("CTR_DIR", ctrDir)
	t.Setenv("PATH", ctrDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	image := []byte("image archive")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls, err := os.OpenFile(filepath.Join(ctrDir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Errorf("recording download: %v", err)
			return
		}
		defer calls.Close()
		if _, err := calls.WriteString("download\n"); err != nil {
			t.Errorf("recording download: %v", err)
		}
		_, _ = w.Write(image)
	}))
	defer server.Close()

	hash := sha256.Sum256(image)
	task := &LoadImageTask{
		Sources: []string{server.URL + "/image.tar"},
		Hash:    hex.EncodeToString(hash[:]),
	}
	target := &local.LocalTarget{CacheDir: t.TempDir()}
	if err := task.RenderLocal(target, nil, task, task); err != nil {
		t.Fatalf("RenderLocal() error = %v", err)
	}

	calls, err := os.ReadFile(filepath.Join(ctrDir, "calls"))
	if err != nil {
		t.Fatalf("reading calls: %v", err)
	}
	expected := []string{"download", "version", "version", "version", "--namespace k8s.io images import -"}
	if actual := strings.Split(strings.TrimSpace(string(calls)), "\n"); !reflect.DeepEqual(actual, expected) {
		t.Fatalf("unexpected calls.  expected=%q, actual=%q", expected, actual)
	}
}

// hungCtr stands in for a containerd that answers "ctr version" and never finishes an import.
const hungCtr = `#!/bin/sh
case "$1" in
version)
	;;
*)
	exec sleep 10
	;;
esac
`

func TestLoadImageTask_ImportTimeout(t *testing.T) {
	ctrDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctrDir, "ctr"), []byte(hungCtr), 0o755); err != nil { //nolint:gosec // The fake ctr must be executable.
		t.Fatalf("writing fake ctr: %v", err)
	}
	t.Setenv("PATH", ctrDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	timeout := ctrImportTimeout
	ctrImportTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ctrImportTimeout = timeout })

	image := []byte("image archive")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(image)
	}))
	defer server.Close()

	hash := sha256.Sum256(image)
	task := &LoadImageTask{
		Sources: []string{server.URL + "/image.tar"},
		Hash:    hex.EncodeToString(hash[:]),
	}
	target := &local.LocalTarget{CacheDir: t.TempDir()}

	err := task.RenderLocal(target, nil, task, task)
	if !errors.Is(err, errCtrImport) || !strings.Contains(err.Error(), "did not finish within") {
		t.Fatalf("RenderLocal() error = %v, expected an import timeout", err)
	}
}
