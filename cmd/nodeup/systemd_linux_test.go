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
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestSilenceSystemdStatus(t *testing.T) {
	tests := []struct {
		name     string
		euid     int
		statErr  error
		killErr  error
		wantCall bool
	}{
		{
			name:     "root with systemd sends SIGRTMIN+21 to PID 1",
			euid:     0,
			wantCall: true,
		},
		{
			name:     "non-root skips signal",
			euid:     1000,
			wantCall: false,
		},
		{
			name:     "missing systemd runtime dir skips signal",
			euid:     0,
			statErr:  os.ErrNotExist,
			wantCall: false,
		},
		{
			name:     "kill error is non-fatal",
			euid:     0,
			killErr:  errors.New("eperm"),
			wantCall: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var called bool
			var gotPID int
			var gotSig syscall.Signal

			silenceSystemdStatus(
				func() int { return tc.euid },
				func(path string) (os.FileInfo, error) {
					if path != systemdRunDir {
						t.Errorf("stat path = %q, want %q", path, systemdRunDir)
					}
					return nil, tc.statErr
				},
				func(pid int, sig syscall.Signal) error {
					called = true
					gotPID = pid
					gotSig = sig
					return tc.killErr
				},
			)

			if called != tc.wantCall {
				t.Fatalf("kill called = %v, want %v", called, tc.wantCall)
			}
			if tc.wantCall {
				if gotPID != 1 || gotSig != systemdDisableConsoleStatusSignal {
					t.Errorf("kill(%d, %d), want kill(1, %d)", gotPID, gotSig, systemdDisableConsoleStatusSignal)
				}
			}
		})
	}
}
