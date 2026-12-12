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
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func nodeArtifacts(t *testing.T) (*Artifacts, string) {
	t.Helper()
	root := t.TempDir()
	a, err := NewArtifacts(root)
	if err != nil {
		t.Fatalf("NewArtifacts(%q) unexpected error: %v", root, err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Errorf("Artifacts.Close() unexpected error: %v", err)
		}
	})
	return a, root
}

func checkNodeFile(t *testing.T, root, relPath, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, relPath))
	if err != nil {
		t.Errorf("reading %s: %v", relPath, err)
		return
	}
	if string(data) != want {
		t.Errorf("%s = %q, want %q", relPath, data, want)
	}
}

func gzipBytes(t testing.TB, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func logFrame(name, data string) string {
	return "F" + name + "\x00" + base64.StdEncoding.EncodeToString([]byte(data)) + "!"
}

func gzipLogFrame(t testing.TB, kind byte, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteByte(kind)
	buf.WriteString(name)
	buf.WriteByte(0)
	buf.Write(gzipBytes(t, data))
	return buf.Bytes()
}

// TestNodeBatch executes the generated bash script in a minimal PATH containing
// only the selected encoder (gzip or base64), verifying tool guards, stderr
// merging on commands, collision-safe /var/log handling, and BGP collection.
func TestNodeBatch(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("requires bash")
	}
	gzipBin, err := exec.LookPath("gzip")
	if err != nil {
		t.Skip("requires gzip")
	}
	base64Bin, err := exec.LookPath("base64")
	if err != nil {
		t.Skip("requires base64")
	}

	const nodeStubs = `
sudo() { shift; "$@"; }
test() {
  case "$1:$2" in
    -d:/var/log|-d:/etc/containerd|-r:/etc/hosts|-r:/proc/modules|-r:/var/lib/kubelet/kubelet.conf) return 0 ;;
  esac
  builtin test "$@"
}
journalctl() { printf 'journal %s' "$*"; }
systemctl() { printf 'docker.service loaded active running\nkubelet.service loaded failed\n'; }
iptables() { :; }
nft() { printf 'partial rules'; printf ' warn' >&2; return 12; }
ip() { :; }
ss() { printf '%s' "$*"; }
pgrep() { printf '123\n'; }
nsenter() { printf '%s' "$*"; }
conntrack() { printf '%s' "$*"; }
kubectl() { printf '%s' "$*"; }
sysctl() { :; }
cat() { printf '%s' "$1"; }
find() {
  if [[ $1 == /var/log ]]; then
    printf '%s\0' /var/log/{kern,docker,node-problem-detector,aws-routed-eni/ipamd,unexpected}.log /var/log/kern.log.1
  else
    printf '%s\0' '/etc/containerd/certs.d/registry.example/hosts.toml' '/etc/containerd/CNI config.template' '/etc/containerd/ignore.pem'
  fi
}
`

	modes := []struct {
		name string
		bin  string
		bgp  bool
	}{
		{name: "gzip-standard", bin: gzipBin, bgp: false},
		{name: "gzip-calico", bin: gzipBin, bgp: true},
		{name: "base64-fallback", bin: base64Bin, bgp: false},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			binDir := t.TempDir()
			if err := os.Symlink(mode.bin, filepath.Join(binDir, filepath.Base(mode.bin))); err != nil {
				t.Fatal(err)
			}

			a, root := nodeArtifacts(t)
			cmd := exec.CommandContext(t.Context(), bash, "-s")
			cmd.Env = []string{
				"PATH=" + binDir,
				"KUBECONFIG=/tmp/test-kubeconfig",
			}
			cmd.Stdin = strings.NewReader(nodeStubs + nodeBatch(mode.bgp))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			out, err := cmd.Output()
			if err != nil || stderr.Len() != 0 {
				t.Fatalf("bash failed: err=%v stderr=%q", err, stderr.String())
			}

			started, err := readBatch(iotest.OneByteReader(bytes.NewReader(out)), a, "node")
			if !started {
				t.Fatal("readBatch() started = false, want true")
			}
			if err == nil || !strings.Contains(err.Error(), "nft list ruleset") || !strings.Contains(err.Error(), "12") {
				t.Fatalf("readBatch() err = %v, want nft exit 12", err)
			}

			wantFiles := map[string]string{
				"kern.log":                  "journal --output=short-precise -k",
				"journal.log":               "journal --output=short-precise",
				"docker.log":                "journal --output=cat -u docker.service",
				"kubelet.log":               "journal --output=cat -u kubelet.service",
				"var-log-kern.log":          "/var/log/kern.log",
				"var-log-docker.log":        "/var/log/docker.log",
				"node-problem-detector.log": "/var/log/node-problem-detector.log",
				"kern.log.1":                "/var/log/kern.log.1",
				"aws-routed-eni_ipamd.log":  "/var/log/aws-routed-eni/ipamd.log",
				"nftables-ruleset.log":      "partial rules warn",
				"containerd/certs.d/registry.example/hosts.toml": "/etc/containerd/certs.d/registry.example/hosts.toml",
				"containerd/CNI config.template":                 "/etc/containerd/CNI config.template",
				"dns-controller.log":                             "logs -n kube-system --all-containers -l k8s-app=dns-controller",
			}
			for relPath, want := range wantFiles {
				checkNodeFile(t, root, "node/"+relPath, want)
			}

			absent := []string{
				"unexpected.log",
				"containerd/ignore.pem",
				"var-log-node-problem-detector.log",
				"iptables-filter.log",
			}
			if mode.bgp {
				checkNodeFile(t, root, "node/bgp-protocols.log", "-t 123 -m -- birdcl -s /var/run/calico/bird.ctl show protocols all")
				checkNodeFile(t, root, "node/bird.cfg", "-t 123 -m -- cat /etc/calico/confd/config/bird.cfg")
				checkNodeFile(t, root, "node/bgp-conntrack.log", "-L -p tcp --dport 179")
			} else {
				absent = append(absent, "bgp-protocols.log", "bird.cfg", "bgp-conntrack.log", "bgp-sockets.log")
			}
			for _, relPath := range absent {
				if _, err := os.Stat(filepath.Join(root, "node", relPath)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("unexpected artifact %s (stat err = %v)", relPath, err)
				}
			}
		})
	}
}

func TestReadBatchInterrupted(t *testing.T) {
	innerGzip := gzipBytes(t, []byte("!D\x00\n\xff\x00"))
	partial := strings.Repeat("node ready\n", 2000)

	t.Run("base64", func(t *testing.T) {
		a, root := nodeArtifacts(t)
		stream := batchMagic +
			logFrame("kern.log.gz", string(innerGzip)) +
			strings.TrimSuffix(logFrame("journal.log", partial), "!")

		started, err := readBatch(strings.NewReader(stream), a, "node")
		if !started || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readBatch() = (started=%t, err=%v), want (true, ErrUnexpectedEOF)", started, err)
		}
		checkNodeFile(t, root, "node/kern.log.gz", string(innerGzip))
		checkNodeFile(t, root, "node/journal.log", partial)
	})

	t.Run("gzip", func(t *testing.T) {
		a, root := nodeArtifacts(t)
		var stream bytes.Buffer
		stream.WriteString(batchMagic)
		// Wrap an already-compressed .gz file in an outer Z frame: readBatch
		// must unwrap only the outer layer and keep kern.log.gz byte-exact.
		stream.Write(gzipLogFrame(t, 'Z', "kern.log.gz", innerGzip))
		truncated := gzipLogFrame(t, 'Z', "journal.log", []byte(partial))
		stream.Write(truncated[:len(truncated)-8]) // drop gzip trailer

		started, err := readBatch(&stream, a, "node")
		if !started || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readBatch(gzip) = (started=%t, err=%v), want (true, ErrUnexpectedEOF)", started, err)
		}
		checkNodeFile(t, root, "node/kern.log.gz", string(innerGzip))
		gotJournal, readErr := os.ReadFile(filepath.Join(root, "node/journal.log"))
		if readErr != nil || len(gotJournal) == 0 || !strings.HasPrefix(partial, string(gotJournal)) {
			t.Fatalf("expected non-empty partial journal prefix, got len=%d err=%v", len(gotJournal), readErr)
		}
	})
}

func TestReadBatchCorruptFrame(t *testing.T) {
	t.Run("base64 recovers", func(t *testing.T) {
		a, root := nodeArtifacts(t)
		stream := batchMagic + "Fbad.log\x00%%%%!" + logFrame("kern.log", "good") + "D\x00"
		_, err := readBatch(strings.NewReader(stream), a, "node")
		var corrupt base64.CorruptInputError
		if !errors.As(err, &corrupt) || !strings.Contains(err.Error(), "bad.log") {
			t.Fatalf("readBatch() err = %v, want CorruptInputError naming bad.log", err)
		}
		checkNodeFile(t, root, "node/kern.log", "good")
	})

	t.Run("gzip header corrupt", func(t *testing.T) {
		a, _ := nodeArtifacts(t)
		stream := batchMagic + "Zbad.log\x00not-gzip-data"
		started, err := readBatch(strings.NewReader(stream), a, "node")
		if !started || !errors.Is(err, gzip.ErrHeader) {
			t.Fatalf("readBatch() = (started=%t, err=%v), want (true, gzip.ErrHeader)", started, err)
		}
	})
}

func TestReadBatchRejectsUnsafePathsAndRecovers(t *testing.T) {
	badPaths := []string{
		"../outside",
		"containerd/../../outside",
		"/outside",
		`..\outside`,
		"a//b",
		"./outside",
	}
	for _, encoding := range []string{"base64", "gzip"} {
		for _, badPath := range badPaths {
			t.Run(encoding+"/"+badPath, func(t *testing.T) {
				a, root := nodeArtifacts(t)
				var stream bytes.Buffer
				stream.WriteString(batchMagic)
				if encoding == "base64" {
					stream.WriteString(logFrame(badPath, "bad"))
					stream.WriteString(logFrame("journal.log", "good"))
				} else {
					stream.Write(gzipLogFrame(t, 'Z', badPath, []byte("bad")))
					stream.Write(gzipLogFrame(t, 'Z', "journal.log", []byte("good")))
				}
				stream.WriteString("D\x00")

				started, err := readBatch(&stream, a, "node")
				if !started || err == nil || !strings.Contains(err.Error(), "unsafe") {
					t.Fatalf("readBatch() = (started=%t, err=%v), want unsafe path error", started, err)
				}
				if _, err := os.Stat(filepath.Join(root, "outside")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("unsafe frame escaped node directory: stat err = %v", err)
				}
				checkNodeFile(t, root, "node/journal.log", "good")
			})
		}
	}
}

func BenchmarkNodeFrameDecode(b *testing.B) {
	payload := []byte(strings.Repeat("Dec 04 01:23:34 node kubelet[420]: reconciler succeeded for kube-system/coredns\n", 12000))

	b.Run("base64", func(b *testing.B) {
		wire := base64.StdEncoding.EncodeToString(payload) + "!"
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		var sr strings.Reader
		for b.Loop() {
			sr.Reset(wire)
			body := base64FrameBody{r: bufio.NewReaderSize(&sr, batchReaderSize)}
			n, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, body))
			if err != nil || n != int64(len(payload)) {
				b.Fatalf("decoded %d bytes (want %d): %v", n, len(payload), err)
			}
		}
		b.ReportMetric(float64(len(wire))/float64(len(payload)), "wire/raw")
	})

	b.Run("gzip-fast", func(b *testing.B) {
		wire := gzipBytes(b, payload)
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		var br bytes.Reader
		var gz *gzip.Reader
		for b.Loop() {
			br.Reset(wire)
			var err error
			if gz == nil {
				gz, err = gzip.NewReader(&br)
			} else {
				err = gz.Reset(&br)
			}
			if err != nil {
				b.Fatal(err)
			}
			gz.Multistream(false)
			n, err := io.Copy(io.Discard, io.LimitReader(gz, int64(len(payload))+1))
			if err != nil || n != int64(len(payload)) {
				b.Fatalf("decoded %d bytes (want %d): %v", n, len(payload), err)
			}
		}
		b.ReportMetric(float64(len(wire))/float64(len(payload)), "wire/raw")
	})
}
