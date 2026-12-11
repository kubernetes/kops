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

package model

import (
	_ "embed"
	"os"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
)

// GCEBuilder writes the GCE-specific configuration
type GCEBuilder struct {
	*NodeupModelContext
}

var _ fi.NodeupModelBuilder = &GCEBuilder{}

// gceRsyslogConsolePath is the rsyslog configuration that the GCE guest environment installs. Its
// only rule sends all daemon and kernel logs to the serial console.
var gceRsyslogConsolePath = "/etc/rsyslog.d/90-google.conf"

//go:embed resources/90-google.conf
var gceRsyslogConsoleConf string

func (b *GCEBuilder) Build(c *fi.NodeupModelBuilderContext) error {
	if b.CloudProvider() != kops.CloudProviderGCE {
		return nil
	}

	// Keep info-level daemon logs off the serial console. The console is a 115200 bps UART, and
	// systemd blocks on it behind the output of nodeup, containerd and kubelet when it writes unit
	// status during boot. Kernel messages and daemon warnings stay on the console.
	if _, err := os.Stat(gceRsyslogConsolePath); err == nil {
		// rsyslog reads its configuration only at startup.
		onChangeExecute := [][]string{
			{"systemctl", "try-restart", "rsyslog.service"},
		}
		if b.Distribution.IsUbuntu() {
			// rsyslog runs as user syslog on Ubuntu, and systemd resets the group of the console
			// to tty when a unit that writes to it stops.
			onChangeExecute = append([][]string{{"chgrp", "syslog", "/dev/console"}}, onChangeExecute...)
		}
		c.AddTask(&nodetasks.File{
			Path:            gceRsyslogConsolePath,
			Contents:        fi.NewStringResource(gceRsyslogConsoleConf),
			Type:            nodetasks.FileType_File,
			OnChangeExecute: onChangeExecute,
		})
	}

	return nil
}
