//go:build linux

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

package main

import (
	"os"
	"syscall"

	"k8s.io/klog/v2"
)

// systemdDisableConsoleStatusSignal is glibc SIGRTMIN+21 (34 + 21 = 55), which
// instructs systemd PID 1 to stop printing boot status lines to /dev/console.
// Without this, high-volume bootstrap logs forwarded to a 115200-baud serial
// console stall PID 1 on every unit state change until nodeup finishes.
const (
	systemdDisableConsoleStatusSignal = syscall.Signal(55)
	systemdRunDir                     = "/run/systemd/system"
)

func silenceSystemdConsoleStatus() {
	silenceSystemdStatus(os.Geteuid, os.Stat, syscall.Kill)
}

func silenceSystemdStatus(
	geteuid func() int,
	stat func(string) (os.FileInfo, error),
	kill func(int, syscall.Signal) error,
) {
	if geteuid() != 0 {
		return
	}
	if _, err := stat(systemdRunDir); err != nil {
		return
	}
	if err := kill(1, systemdDisableConsoleStatusSignal); err != nil {
		klog.Warningf("failed to disable systemd console status output: %v", err)
	}
}
