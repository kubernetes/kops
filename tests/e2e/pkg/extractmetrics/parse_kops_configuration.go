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

// parseKopsConfigurationLog scans kops-configuration.log for nodeup start, config readiness, kubelet restart, and completion milestones.
func parseKopsConfigurationLog(filePath string, ref time.Time, b *nodeBuilder) error {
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

	recordFinish := !b.hasEvent(EventNodeupFinished)
	var lastKlogTS time.Time
	var inRun bool
	var seenConfigReady bool
	for scanner.Scan() {
		line := scanner.Text()
		ts, hasTS := parseKlogTimestamp(line, ref)
		if hasTS {
			lastKlogTS = ts
			if !inRun {
				b.addEvent(EventNodeupStart, ts, "kops-configuration.log")
				inRun = true
				seenConfigReady = false
			}

			// Once nodeup downloads assets or starts executing tasks, it has obtained its
			// NodeupConfig (whether from state store on control plane or kops-controller on workers).
			if !seenConfigReady && (strings.Contains(line, `Downloading "`) || strings.Contains(line, `Executing task "`) || strings.Contains(line, `Building SecretStore`)) {
				b.addEvent(EventNodeupConfigReady, ts, "kops-configuration.log")
				seenConfigReady = true
			}
			if strings.Contains(line, `Restarting service "kubelet.service"`) {
				b.addEvent(EventKubeletStarted, ts, "kops-configuration.log")
			}
		} else if (line == "success" || strings.Contains(line, "Finished kops-configuration.service")) && !lastKlogTS.IsZero() {
			if recordFinish {
				b.addEvent(EventNodeupFinished, lastKlogTS, "kops-configuration.log")
			}
			inRun = false
			seenConfigReady = false
		}
	}
	return scanner.Err()
}
