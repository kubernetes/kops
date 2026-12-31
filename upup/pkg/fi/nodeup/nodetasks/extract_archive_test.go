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

package nodetasks

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
	"k8s.io/kops/upup/pkg/fi"
)

type tarEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     string
	linkname string
}

func makeTarZstd(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	tw := tar.NewWriter(zw)
	for _, entry := range entries {
		mode := entry.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{
			Name:     entry.name,
			Typeflag: entry.typeflag,
			Mode:     mode,
			Size:     int64(len(entry.body)),
			Linkname: entry.linkname,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader %q: %v", entry.name, err)
		}
		if entry.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(entry.body)); err != nil {
				t.Fatalf("Write %q: %v", entry.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zstd Close: %v", err)
	}
	return buf.Bytes()
}

func TestExtractArchive_StripPrefixIdempotentAndUpgrade(t *testing.T) {
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "opt", "kata")
	archiveV1 := makeTarZstd(t, []tarEntry{
		{name: "./etc/resolv.conf", typeflag: tar.TypeReg, body: "must-be-ignored"},
		{name: "./opt/kata/bin/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "./opt/kata/bin/shim", typeflag: tar.TypeReg, mode: 0o755, body: "v1"},
		{name: "./opt/kata/bin/shim-link", typeflag: tar.TypeSymlink, linkname: "shim"},
		{name: "./opt/kata/bin/shim-hard", typeflag: tar.TypeLink, linkname: "./opt/kata/bin/shim"},
	})

	task := &ExtractArchive{
		Name:        "kata-static-v1.tar.zst",
		Dest:        dest,
		StripPrefix: "opt/kata",
		Hash:        "sha256:v1",
		Source:      fi.NewBytesResource(archiveV1),
	}
	if found, err := task.Find(nil); err != nil || found != nil {
		t.Fatalf("Find before extract = (%v, %v), want (nil, nil)", found, err)
	}
	if err := task.extract(); err != nil {
		t.Fatalf("extract v1 failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "etc", "resolv.conf")); !os.IsNotExist(err) {
		t.Fatalf("entry outside StripPrefix was extracted")
	}
	got, err := os.ReadFile(filepath.Join(dest, "bin", "shim"))
	if err != nil || string(got) != "v1" {
		t.Fatalf("shim = (%q, %v), want v1", got, err)
	}
	linkTarget, err := os.Readlink(filepath.Join(dest, "bin", "shim-link"))
	if err != nil || linkTarget != "shim" {
		t.Fatalf("symlink = (%q, %v), want shim", linkTarget, err)
	}
	if found, err := task.Find(nil); err != nil || found == nil || found.Hash != "sha256:v1" {
		t.Fatalf("Find after extract = (%+v, %v), want hash sha256:v1", found, err)
	}

	archiveV2 := makeTarZstd(t, []tarEntry{
		{name: "opt/kata/bin/shim", typeflag: tar.TypeReg, mode: 0o755, body: "v2"},
	})
	taskV2 := &ExtractArchive{
		Name:        "kata-static-v2.tar.zst",
		Dest:        dest,
		StripPrefix: "opt/kata",
		Hash:        "sha256:v2",
		Source:      fi.NewBytesResource(archiveV2),
	}
	if found, err := taskV2.Find(nil); err != nil || found != nil {
		t.Fatalf("Find for v2 before upgrade = (%v, %v), want (nil, nil)", found, err)
	}
	if err := taskV2.extract(); err != nil {
		t.Fatalf("extract v2 failed: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(dest, "bin", "shim"))
	if err != nil || string(got) != "v2" {
		t.Fatalf("shim after upgrade = (%q, %v), want v2", got, err)
	}
}

func TestExtractArchive_RejectsEscape(t *testing.T) {
	cases := []struct {
		name  string
		entry tarEntry
	}{
		{name: "dotdot path", entry: tarEntry{name: "../evil", typeflag: tar.TypeReg, body: "x"}},
		{name: "relative symlink escape", entry: tarEntry{name: "opt/kata/escape", typeflag: tar.TypeSymlink, linkname: "../../etc/passwd"}},
		{name: "absolute symlink escape", entry: tarEntry{name: "opt/kata/escape", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}},
		{name: "hardlink outside prefix", entry: tarEntry{name: "opt/kata/escape", typeflag: tar.TypeLink, linkname: "etc/passwd"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "opt", "kata")
			task := &ExtractArchive{
				Name:        "bad.tar.zst",
				Dest:        dest,
				StripPrefix: "opt/kata",
				Source:      fi.NewBytesResource(makeTarZstd(t, []tarEntry{tc.entry})),
			}
			if err := task.extract(); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
