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
	"regexp"
	"strings"
	"time"
)

// cloud-init banner: "Cloud-init v. 26.2... running 'modules:final' at Fri, 11 Dec 2026 22:41:52 +0000."
var cloudInitFinalRe = regexp.MustCompile(`running 'modules:final' at ([^.]+)\.`)

// parseCloudInitOutput extracts the startup script timestamp from cloud-init-output.log when not found in journal.log.
func parseCloudInitOutput(filePath string, ref time.Time, b *nodeBuilder) error {
	if b.hasEvent(EventStartupScriptStart) {
		return nil
	}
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
	var modulesFinalTS time.Time
	var recordedForBlock bool
	for scanner.Scan() {
		line := scanner.Text()
		if m := cloudInitFinalRe.FindStringSubmatch(line); len(m) == 2 {
			if ts, err := time.Parse(time.RFC1123Z, strings.TrimSpace(m[1])); err == nil {
				modulesFinalTS = ts.UTC()
				recordedForBlock = false
			}
			continue
		}
		if recordedForBlock || modulesFinalTS.IsZero() {
			continue
		}
		if strings.Contains(line, "== nodeup node config starting ==") {
			b.addEvent(EventStartupScriptStart, modulesFinalTS, "cloud-init-output.log")
			recordedForBlock = true
		} else if _, ok := parseKlogTimestamp(line, ref); ok {
			b.addEvent(EventStartupScriptStart, modulesFinalTS, "cloud-init-output.log")
			recordedForBlock = true
		}
	}
	return scanner.Err()
}
