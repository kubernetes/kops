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
	"path/filepath"
	"testing"
)

func TestInitConfigStateStore(t *testing.T) {
	writeConfig := func(t *testing.T, content string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("writing config: %v", err)
		}
		return p
	}

	tests := []struct {
		name   string
		config string
		env    string
		flag   string
		want   string
	}{
		{
			name: "nothing set",
			want: "",
		},
		{
			name:   "config file",
			config: "kops_state_store: s3://from-config\n",
			want:   "s3://from-config",
		},
		{
			name:   "config file key is case-insensitive",
			config: "KOPS_STATE_STORE: s3://from-config/\n",
			want:   "s3://from-config",
		},
		{
			name:   "json config file",
			config: `{"kops_state_store": "s3://from-json"}`,
			want:   "s3://from-json",
		},
		{
			name:   "env overrides config file",
			config: "kops_state_store: s3://from-config\n",
			env:    "s3://from-env",
			want:   "s3://from-env",
		},
		{
			name:   "flag overrides env and config file",
			config: "kops_state_store: s3://from-config\n",
			env:    "s3://from-env",
			flag:   "s3://from-flag//",
			want:   "s3://from-flag",
		},
		{
			name: "bare scheme keeps its slashes",
			flag: "k8s://",
			want: "k8s://",
		},
		{
			name:   "invalid config file is ignored",
			config: "kops_state_store: [not, a, string]\n",
			want:   "",
		},
	}

	stateFlag := rootCommand.cobraCommand.PersistentFlags().Lookup("state")
	t.Cleanup(func() {
		rootCommand.configFile = ""
		rootCommand.RegistryPath = ""
		stateFlag.Changed = false
	})

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("KOPS_STATE_STORE", tc.env)

			rootCommand.configFile = ""
			if tc.config != "" {
				rootCommand.configFile = writeConfig(t, tc.config)
			}
			rootCommand.RegistryPath = ""
			stateFlag.Changed = false
			if tc.flag != "" {
				if err := stateFlag.Value.Set(tc.flag); err != nil {
					t.Fatalf("setting --state: %v", err)
				}
				stateFlag.Changed = true
			}

			initConfig()

			if rootCommand.RegistryPath != tc.want {
				t.Errorf("RegistryPath = %q, want %q", rootCommand.RegistryPath, tc.want)
			}
		})
	}
}

func TestReadStateStoreFromConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		want    string
		wantErr bool
	}{
		{name: "string value", config: "kops_state_store: s3://bucket\n", want: "s3://bucket"},
		{name: "blank value is unset", config: "kops_state_store:\n", want: ""},
		{name: "missing key", config: "other: value\n", want: ""},
		{name: "non-string value", config: "kops_state_store: [a, b]\n", wantErr: true},
		{name: "duplicate keys are rejected", config: "kops_state_store: s3://first\nkops_state_store: s3://second\n", wantErr: true},
		{name: "explicit key wins over trailing merge", config: "defaults: &d\n  kops_state_store: s3://merged\nkops_state_store: s3://explicit\n<<: *d\n", want: "s3://explicit"},
		{name: "uppercase key wins over lowercase", config: "kops_state_store: s3://lower\nKOPS_STATE_STORE: s3://upper\n", want: "s3://upper"},
		{name: "null entry does not hide set entry", config: "KOPS_STATE_STORE:\nkops_state_store: s3://lower\n", want: "s3://lower"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(p, []byte(tc.config), 0o600); err != nil {
				t.Fatalf("writing config: %v", err)
			}
			got, err := readStateStoreFromConfig(p)
			if (err != nil) != tc.wantErr {
				t.Fatalf("readStateStoreFromConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("readStateStoreFromConfig() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrimTrailingSlashes(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "/", want: "/"},
		{in: "//", want: "/"},
		{in: "/tmp/state//", want: "/tmp/state"},
		{in: "file://", want: "file://"},
		{in: "file:///", want: "file:///"},
		{in: "file:////", want: "file:///"},
		{in: "file:///tmp/state//", want: "file:///tmp/state"},
		{in: "k8s://", want: "k8s://"},
		{in: "k8s:///", want: "k8s://"},
		{in: "s3://bucket//", want: "s3://bucket"},
		{in: "s3://bucket", want: "s3://bucket"},
	}
	for _, tc := range tests {
		if got := trimTrailingSlashes(tc.in); got != tc.want {
			t.Errorf("trimTrailingSlashes(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
