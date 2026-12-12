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

// Package dump collects cloud, Kubernetes, and node diagnostic artifacts into
// a confined output directory along with a bounded machine-readable summary.
package dump

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"unicode"
)

// SummaryFileName is the root artifact holding the machine-readable dump summary.
const SummaryFileName = "dump-summary.json"

var binaryLogMagic = [][]byte{
	[]byte("\x1f\x8b"),          // gzip
	[]byte("BZh"),               // bzip2
	[]byte("\xfd7zXZ\x00"),      // xz
	[]byte("PK\x03\x04"),        // zip
	[]byte("\x28\xb5\x2f\xfd"),  // zstd
	[]byte("\x04\x22\x4d\x18"),  // lz4
	[]byte("LPKSHHRH"),          // systemd journal
	[]byte("\x7fELF"),           // ELF binary
	[]byte("\x89PNG\r\n\x1a\n"), // PNG image
}

// Artifacts manages confined artifact writes and a concurrency-safe diagnostic
// summary for a single dump run. Callers must call Close after all collectors
// complete to publish SummaryFileName and release directory handles.
type Artifacts struct {
	root    *os.Root
	mu      sync.Mutex
	closed  bool
	summary summary
}

// NewArtifacts opens or creates dir as a confined artifact root and removes
// any stale SummaryFileName from a previous run.
func NewArtifacts(dir string) (*Artifacts, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// Remove any previous summary immediately so an interrupted run never
	// leaves an earlier run's verdict behind.
	if err := root.Remove(SummaryFileName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		_ = root.Close()
		return nil, err
	}
	return &Artifacts{
		root:    root,
		summary: newSummary(),
	}, nil
}

// Close atomically writes SummaryFileName and closes the underlying directory
// handle. Calling Close more than once is a safe no-op.
func (a *Artifacts) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	summaryErr := a.writeSummaryLocked()
	a.mu.Unlock()

	return errors.Join(summaryErr, a.root.Close())
}

// safeComponent reports whether s is a single portable, safe path segment.
func safeComponent(s string) bool {
	if s == "" || s == "." || len(s) > 255 {
		return false
	}
	// Reject Windows drive-letter prefixes such as "C:".
	if len(s) == 2 && s[1] == ':' && s[0] != ':' {
		return false
	}
	if strings.ContainsAny(s, `/\`) {
		return false
	}
	if !fs.ValidPath(s) {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

// validArtifactPath validates every slash-separated segment before cleaning or
// joining so directory traversal components cannot be collapsed away.
func validArtifactPath(rel string) bool {
	if rel == "" {
		return false
	}
	for part := range strings.SplitSeq(rel, "/") {
		if !safeComponent(part) {
			return false
		}
	}
	return true
}

// artifactWriter lazily creates a temporary file inside root on the first
// non-empty write so empty or failed streams never leave zero-byte artifacts
// or empty directories behind.
type artifactWriter struct {
	root    *os.Root
	name    string
	tmp     string
	file    *os.File
	written int64
}

func (w *artifactWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.file == nil {
		dir := path.Dir(w.name)
		if dir != "." {
			if err := w.root.MkdirAll(dir, 0o750); err != nil {
				return 0, err
			}
		}
		w.tmp = path.Join(dir, ".dump-"+rand.Text())
		f, err := w.root.OpenFile(w.tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return 0, err
		}
		w.file = f
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (a *Artifacts) write(rel string, partialOK bool, encode func(io.Writer) error) (bool, error) {
	if !validArtifactPath(rel) {
		return false, fmt.Errorf("unsafe artifact path %q", rel)
	}
	w := &artifactWriter{root: a.root, name: rel}
	err := encode(w)
	if w.file == nil {
		return false, err
	}
	err = errors.Join(err, w.file.Close())
	if w.written == 0 || (err != nil && !partialOK) {
		return false, errors.Join(err, a.root.Remove(w.tmp))
	}
	if renameErr := a.root.Rename(w.tmp, rel); renameErr != nil {
		return false, errors.Join(err, renameErr, a.root.Remove(w.tmp))
	}
	if rel != SummaryFileName {
		a.recordArtifact(rel)
	}
	return true, err
}

// writeFile atomically writes structured output to rel using a pooled buffer.
// Partial output is discarded if encode returns an error.
func (a *Artifacts) writeFile(rel string, encode func(io.Writer) error) error {
	_, err := a.write(rel, false, func(dst io.Writer) error {
		bw := sanitizeWriterPool.Get().(*bufio.Writer)
		bw.Reset(dst)
		defer func() {
			bw.Reset(io.Discard)
			sanitizeWriterPool.Put(bw)
		}()
		if err := encode(bw); err != nil {
			return err
		}
		return bw.Flush()
	})
	return err
}

// writeLog streams src into rel, preserving binary/compressed payloads
// byte-for-byte and passing text streams through sanitizeStream. Partial output
// already received before a read error is retained if non-empty.
func (a *Artifacts) writeLog(rel string, src io.Reader) (bool, error) {
	return a.write(rel, true, func(dst io.Writer) error {
		r := bufio.NewReader(src)
		// Inspect only a small header: a lone NUL or invalid UTF-8 byte is
		// common in text serial consoles and does not indicate binary data.
		// Peek consumes any read error on short inputs, so preserve it.
		header, readErr := r.Peek(8)
		var input io.Reader = r
		if readErr != nil {
			input = bytes.NewReader(header)
			if errors.Is(readErr, io.EOF) {
				readErr = nil
			}
		}
		if isBinaryLog(rel, header) {
			_, err := io.Copy(dst, input)
			return errors.Join(readErr, err)
		}
		return errors.Join(readErr, sanitizeStream(dst, input))
	})
}

func isBinaryLog(name string, header []byte) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".gz", ".tgz", ".bz2", ".xz", ".zip", ".zst", ".zstd",
		".lz4", ".lzma", ".br", ".bin", ".journal", ".journal~", ".tar", ".pcap":
		return true
	}
	for _, magic := range binaryLogMagic {
		if bytes.HasPrefix(header, magic) {
			return true
		}
	}
	return false
}
