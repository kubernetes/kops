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
	"bufio"
	"errors"
	"os"
	"strings"
	"time"
)

// parseJournalLog scans a node's journal.log for kernel boot, systemd unit transitions, and nodeup milestones.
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
	var seenNodeupConfigReady bool
	for scanner.Scan() {
		line := scanner.Text()
		ts, rest, ok := parseJournalLine(line, ref)
		if !ok {
			continue
		}
		if !seenKernelBoot {
			b.addEvent(EventKernelBoot, ts, "journal.log")
			seenKernelBoot = true
		}

		// Fast substring filters avoid unnecessary work across multi-megabyte journals.
		if strings.Contains(rest, "network-online.target") && strings.Contains(rest, "Reached target") {
			b.addEvent(EventNetworkOnline, ts, "journal.log")
		} else if strings.Contains(rest, "== nodeup node config starting ==") {
			b.addEvent(EventStartupScriptStart, ts, "journal.log")
		} else if strings.Contains(rest, "kops-configuration.service") {
			if strings.Contains(rest, "Starting kops-configuration.service") {
				b.addEvent(EventNodeupStart, ts, "journal.log")
				seenNodeupConfigReady = false
			} else if strings.Contains(rest, "Finished kops-configuration.service") {
				b.addEvent(EventNodeupFinished, ts, "journal.log")
			}
		} else if strings.Contains(rest, "containerd.service") && strings.Contains(rest, "Started containerd.service") {
			b.addEvent(EventContainerdStarted, ts, "journal.log")
		} else if strings.Contains(rest, "kubelet.service") && strings.Contains(rest, "Started kubelet.service") {
			b.addEvent(EventKubeletStarted, ts, "journal.log")
		} else if !seenNodeupConfigReady && strings.Contains(rest, "nodeup[") && (strings.Contains(rest, `Downloading "`) || strings.Contains(rest, `Executing task "`) || strings.Contains(rest, `Building SecretStore`)) {
			b.addEvent(EventNodeupConfigReady, ts, "journal.log")
			seenNodeupConfigReady = true
		}
	}
	return scanner.Err()
}

// parseKernLog reads the earliest timestamped line in kern.log as a fallback kernel boot timestamp.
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
			b.addEventIfMissing(EventKernelBoot, ts, "kern.log")
			return nil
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
