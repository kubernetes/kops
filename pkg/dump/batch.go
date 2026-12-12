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
	"fmt"
	"io"
	"strings"
)

// Framed streaming protocol (v1) sent over a single SSH session per node.
//
// Command output sizes are unknown until completion, so each item is framed
// without writing temporary files on the node. The stream starts with
// batchMagic followed by NUL-terminated headers:
//
//   - Z<path>\0<gzip-member>        gzip-compressed command or file output
//   - W<path>\0<gzip-member>        gzip-compressed /var/log file (collision-safe)
//   - F<path>\0<base64-payload>!    base64-encoded command or file output
//   - V<path>\0<base64-payload>!    base64-encoded /var/log file (collision-safe)
//   - E<message>\0                  non-zero command exit diagnostic
//   - D\0                           clean end-of-batch sentinel
//
// Each gzip frame is a single self-delimiting gzip member decoded with
// Multistream(false), which verifies CRC32/ISIZE and leaves the reader at the
// exact next header byte. Missing D\0 distinguishes a mid-batch transport drop
// from a completed run.
const (
	batchMagic         = "kops-dump-v1\x00"
	maxBatchErrors     = 64
	batchReaderSize    = 32 << 10
	maxDrainFrameBytes = 64 << 20
)

const batchStart = `
printf 'kops-dump-v1\0'
if (( EUID == 0 )); then
  run_root() { "$@"; }
elif command -v sudo >/dev/null 2>&1; then
  run_root() { sudo -n "$@"; }
else
  run_root() { "$@"; }
fi
if printf '' | gzip -1 >/dev/null 2>&1; then
  encode_mode=gzip1
elif printf '' | gzip >/dev/null 2>&1; then
  encode_mode=gzip
else
  encode_mode=base64
fi
status() {
  if (( $1 != 0 )); then
    printf 'E%s: exit %s\0' "$2" "$1"
  fi
}
emit_stream() {
  local kind=$1 path=$2 merge_err=$3
  shift 3
  if [[ $encode_mode == gzip1 ]]; then
    printf '%s%s\0' "$kind" "$path"
    if (( merge_err )); then
      "$@" </dev/null 2>&1 | gzip -1
    else
      "$@" </dev/null | gzip -1
    fi
    local codes=("${PIPESTATUS[@]}")
    status "${codes[0]}" "$*"
    status "${codes[1]}" "gzip encoding $*"
  elif [[ $encode_mode == gzip ]]; then
    printf '%s%s\0' "$kind" "$path"
    if (( merge_err )); then
      "$@" </dev/null 2>&1 | gzip
    else
      "$@" </dev/null | gzip
    fi
    local codes=("${PIPESTATUS[@]}")
    status "${codes[0]}" "$*"
    status "${codes[1]}" "gzip encoding $*"
  else
    local bkind=F
    if [[ $kind == W ]]; then
      bkind=V
    fi
    printf '%s%s\0' "$bkind" "$path"
    if (( merge_err )); then
      "$@" </dev/null 2>&1 | base64
    else
      "$@" </dev/null | base64
    fi
    local codes=("${PIPESTATUS[@]}")
    printf '!'
    status "${codes[0]}" "$*"
    status "${codes[1]}" "base64 encoding $*"
  fi
}
capture() {
  local path=$1
  shift
  emit_stream Z "$path" 1 "$@"
}
capture_file() {
  local kind=$1 path=$2
  shift 2
  emit_stream "$kind" "$path" 0 "$@"
}

if command -v journalctl >/dev/null 2>&1; then
  capture kern.log run_root journalctl --output=short-precise -k
  capture journal.log run_root journalctl --output=short-precise
fi
if command -v systemctl >/dev/null 2>&1 && command -v journalctl >/dev/null 2>&1; then
  run_root systemctl list-units -t service --plain --no-pager --no-legend --all |
  while read -r unit _; do
    case "$unit" in
      node-problem-detector.service|kubelet.service|containerd.service|docker.service|kops-configuration.service)
        capture "${unit%.service}.log" run_root journalctl --output=cat -u "$unit" ;;
    esac
  done
  status "${PIPESTATUS[0]}" 'systemctl list-units'
fi

if command -v iptables >/dev/null 2>&1; then
  capture iptables-nat.log run_root iptables -t nat --list-rules
  capture iptables-filter.log run_root iptables -t filter --list-rules
fi
if command -v nft >/dev/null 2>&1; then
  capture nftables-ruleset.log run_root nft list ruleset
fi
if command -v ip >/dev/null 2>&1; then
  capture ip-routes.log ip route show table all
  capture ip-rules.log ip rule list
  capture ip-link.log ip -s link
fi
if command -v ss >/dev/null 2>&1; then
  capture netstat.log ss -s
fi
`

// Calico's BIRD process shares host networking, but birdcl and the confd
// configuration live inside the container's mount namespace. VXLAN runs no BIRD.
const batchBGP = `
if command -v pgrep >/dev/null 2>&1 && command -v nsenter >/dev/null 2>&1; then
  pid=$(pgrep -xo bird 2>/dev/null)
  if [[ -n $pid ]]; then
    capture bgp-protocols.log run_root nsenter -t "$pid" -m -- birdcl -s /var/run/calico/bird.ctl show protocols all
    capture_file Z bird.cfg run_root nsenter -t "$pid" -m -- cat /etc/calico/confd/config/bird.cfg
  fi
fi
if command -v ss >/dev/null 2>&1; then
  capture bgp-sockets.log run_root ss -tanp state all '( sport = :179 or dport = :179 )'
fi
if command -v conntrack >/dev/null 2>&1; then
  capture bgp-conntrack.log run_root conntrack -L -p tcp --dport 179
elif run_root test -r /proc/net/nf_conntrack; then
  bgp_table() { run_root grep -E 'sport=179|dport=179' /proc/net/nf_conntrack 2>/dev/null || true; }
  capture bgp-conntrack.log bgp_table
fi
`

const batchEnd = `
if run_root test -d /var/log; then
  run_root find /var/log -type f -print0 |
  while IFS= read -r -d '' file; do
    name=${file#/var/log/}
    case "$name" in
      kops-controller.log*|kube-apiserver.log*|kube-scheduler.log*|rescheduler.log*|kube-controller-manager.log*|\
      etcd.log*|etcd-events.log*|etcd-cilium.log*|etcd-leases.log*|glbc.log*|cluster-autoscaler.log*|\
      kube-addon-manager.log*|fluentd.log*|kube-proxy.log*|node-problem-detector.log*|cloud-init-output.log*|\
      startupscript.log*|kern.log*|docker.log*|aws-routed-eni/ipamd.log*|aws-routed-eni/plugin.log*)
        capture_file W "$name" run_root cat "$file" ;;
    esac
  done
  status "${PIPESTATUS[0]}" 'find /var/log'
fi

if command -v kubectl >/dev/null 2>&1 && { [[ -n ${KUBECONFIG:-} ]] || [[ -r ${HOME:-}/.kube/config ]]; }; then
  for app in external-dns dns-controller kops-channels; do
    capture "$app.log" kubectl logs -n kube-system --all-containers -l "k8s-app=$app"
  done
fi
if test -r /etc/hosts; then
  capture_file Z etchosts cat /etc/hosts
fi
if command -v sysctl >/dev/null 2>&1; then
  capture sysctls run_root sysctl -a
fi
if run_root test -r /var/lib/kubelet/kubelet.conf; then
  capture_file Z kubelet.conf run_root cat /var/lib/kubelet/kubelet.conf
fi
if test -r /proc/modules; then
  capture_file Z modules cat /proc/modules
fi

if run_root test -d /etc/containerd; then
  run_root find /etc/containerd -type f -print0 |
  while IFS= read -r -d '' file; do
    case "$file" in
      *.toml|*.template)
        capture_file Z "${file#/etc/}" run_root cat "$file" ;;
    esac
  done
  status "${PIPESTATUS[0]}" 'find /etc/containerd'
fi
printf 'D\0'
`

func nodeBatch(includeBGP bool) string {
	if includeBGP {
		return batchStart + batchBGP + batchEnd
	}
	return batchStart + batchEnd
}

// base64FrameBody presents a single '!'‑terminated base64 frame to
// base64.NewDecoder while leaving the '!' delimiter in the underlying reader
// so readBatch can detect truncated streams.
type base64FrameBody struct {
	r *bufio.Reader
}

func (b base64FrameBody) Read(p []byte) (int, error) {
	if _, err := b.r.Peek(1); err != nil {
		return 0, err
	}
	chunk, _ := b.r.Peek(min(len(p), b.r.Buffered()))
	if idx := bytes.IndexByte(chunk, '!'); idx >= 0 {
		if idx == 0 {
			return 0, io.EOF
		}
		chunk = chunk[:idx]
	}
	return b.r.Read(p[:len(chunk)])
}

// readBatch decodes a v1 framed node log stream into artifacts under dir. It
// reports whether the remote node started executing the batch (used to
// distinguish a refused bastion hop from a reached host).
func readBatch(src io.Reader, artifacts *Artifacts, dir string) (bool, error) {
	r := bufio.NewReaderSize(src, batchReaderSize)
	magic, err := r.ReadSlice(0)
	if err != nil {
		return false, fmt.Errorf("reading node batch header: %w", err)
	}
	if string(magic) != batchMagic {
		return false, errors.New("invalid node batch header")
	}

	written := make(map[string]bool)
	var failures []error
	var gz *gzip.Reader

	appendFailure := func(err error) {
		if err == nil {
			return
		}
		if len(failures) < maxBatchErrors {
			failures = append(failures, err)
		} else if len(failures) == maxBatchErrors {
			failures = append(failures, errors.New("further node batch errors omitted"))
		}
	}

	for {
		header, err := r.ReadSlice(0)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			appendFailure(fmt.Errorf("reading node batch: %w", err))
			return true, errors.Join(failures...)
		}
		if string(header) == "D\x00" {
			return true, errors.Join(failures...)
		}
		if len(header) < 3 {
			appendFailure(errors.New("invalid node batch record"))
			return true, errors.Join(failures...)
		}

		kind := header[0]
		name := string(header[1 : len(header)-1])
		switch kind {
		case 'E':
			appendFailure(fmt.Errorf("node command failed: %s", sanitizeText(name)))

		case 'F', 'V':
			body := base64FrameBody{r: r}
			frameErr := writeFrame(artifacts, dir, name, kind == 'V', written, base64.NewDecoder(base64.StdEncoding, body))
			if frameErr != nil {
				// Drain unread payload so a rejected path or local write error
				// does not desynchronize subsequent frames.
				_, _ = io.Copy(io.Discard, body)
			}
			end, readErr := r.ReadByte()
			if readErr != nil || end != '!' {
				if readErr == nil || errors.Is(readErr, io.EOF) {
					readErr = io.ErrUnexpectedEOF
				}
				appendFailure(frameErr)
				appendFailure(fmt.Errorf("reading frame %q: %w", name, readErr))
				return true, errors.Join(failures...)
			}
			appendFailure(frameErr)

		case 'Z', 'W':
			if gz == nil {
				gz, err = gzip.NewReader(r)
			} else {
				err = gz.Reset(r)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
				appendFailure(fmt.Errorf("reading compressed frame %q: %w", name, err))
				return true, errors.Join(failures...)
			}
			gz.Multistream(false)

			frameErr := writeFrame(artifacts, dir, name, kind == 'W', written, gz)
			// Always drain unread bytes of the current gzip member (bounded
			// against decompression bombs) so r aligns to the next header.
			drained, drainErr := io.Copy(io.Discard, io.LimitReader(gz, maxDrainFrameBytes+1))
			appendFailure(frameErr)
			if drainErr != nil {
				appendFailure(fmt.Errorf("reading compressed frame %q: %w", name, drainErr))
				return true, errors.Join(failures...)
			}
			if drained > maxDrainFrameBytes {
				appendFailure(fmt.Errorf("compressed frame %q exceeded drain limit of %d bytes", name, maxDrainFrameBytes))
				return true, errors.Join(failures...)
			}

		default:
			appendFailure(fmt.Errorf("unknown node batch record %q", kind))
			return true, errors.Join(failures...)
		}
	}
}

func writeFrame(artifacts *Artifacts, dir, name string, fromVarLog bool, written map[string]bool, payload io.Reader) error {
	if !validArtifactPath(name) {
		return fmt.Errorf("unsafe node log path %q", name)
	}
	if fromVarLog {
		name = strings.ReplaceAll(name, "/", "_")
		if written[name] {
			name = "var-log-" + name
		}
	}
	if written[name] {
		return fmt.Errorf("duplicate node log path %q", name)
	}
	wrote, err := artifacts.writeLog(dir+"/"+name, payload)
	if wrote {
		written[name] = true
	}
	if err != nil {
		return fmt.Errorf("writing node log %q: %w", name, err)
	}
	return nil
}
