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
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
	"k8s.io/kops/util/pkg/distributions"
)

func TestGCEBuilderBuild(t *testing.T) {
	tests := []struct {
		name          string
		cloudProvider kops.CloudProviderID
		distribution  distributions.Distribution
		existing      bool
		wantExecute   [][]string
	}{
		{
			name:          "gce debian with google rsyslog config",
			cloudProvider: kops.CloudProviderGCE,
			distribution:  distributions.DistributionDebian13,
			existing:      true,
			wantExecute: [][]string{
				{"systemctl", "try-restart", "rsyslog.service"},
			},
		},
		{
			name:          "gce ubuntu with google rsyslog config",
			cloudProvider: kops.CloudProviderGCE,
			distribution:  distributions.DistributionUbuntu2404,
			existing:      true,
			wantExecute: [][]string{
				{"chgrp", "syslog", "/dev/console"},
				{"systemctl", "try-restart", "rsyslog.service"},
			},
		},
		{
			name:          "gce without google rsyslog config",
			cloudProvider: kops.CloudProviderGCE,
			distribution:  distributions.DistributionDebian13,
		},
		{
			name:          "aws with google rsyslog config",
			cloudProvider: kops.CloudProviderAWS,
			distribution:  distributions.DistributionDebian13,
			existing:      true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "90-google.conf")
			if test.existing {
				if err := os.WriteFile(path, []byte("daemon,kern.* /dev/console\n"), 0o600); err != nil {
					t.Fatalf("writing %s: %v", path, err)
				}
			}
			defer func(p string) { gceRsyslogConsolePath = p }(gceRsyslogConsolePath)
			gceRsyslogConsolePath = path

			context := &fi.NodeupModelBuilderContext{
				Tasks: make(map[string]fi.NodeupTask),
			}
			builder := &GCEBuilder{
				NodeupModelContext: &NodeupModelContext{
					Distribution: test.distribution,
					BootConfig: &nodeup.BootConfig{
						CloudProvider: test.cloudProvider,
					},
				},
			}

			if err := builder.Build(context); err != nil {
				t.Fatalf("Build returned error: %v", err)
			}

			if test.wantExecute == nil {
				if len(context.Tasks) != 0 {
					t.Fatalf("got %d tasks, want none: %v", len(context.Tasks), context.Tasks)
				}
				return
			}

			task, ok := context.Tasks["File/"+path].(*nodetasks.File)
			if !ok || len(context.Tasks) != 1 {
				t.Fatalf("got tasks %v, want only File/%s", context.Tasks, path)
			}
			contents, err := fi.ResourceAsString(task.Contents)
			if err != nil {
				t.Fatalf("reading task contents: %v", err)
			}
			wantConf := "# Built by kOps - do not edit\n" +
				"#\n" +
				"# Google Compute Engine console logging.\n" +
				"#\n" +
				"# daemon: logging of warning severity and above from daemons.\n" +
				"# kern: logging information in case of an unexpected crash during boot.\n" +
				"#\n" +
				"daemon.warning;kern.* /dev/console\n"
			if contents != wantConf {
				t.Errorf("got contents:\n%s\nwant:\n%s", contents, wantConf)
			}
			if !reflect.DeepEqual(task.OnChangeExecute, test.wantExecute) {
				t.Errorf("got OnChangeExecute %v, want %v", task.OnChangeExecute, test.wantExecute)
			}
		})
	}
}
