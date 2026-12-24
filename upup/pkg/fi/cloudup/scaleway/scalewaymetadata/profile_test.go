/*
Copyright 2023 The Kubernetes Authors.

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

package scalewaymetadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/kops/upup/pkg/fi"
)

type testProfile struct {
	AccessKey        string
	SecretKey        string
	DefaultProjectID string
	DefaultRegion    string
	DefaultZone      string
}

const rootProfileConfig = `access_key: SCWAAAAAAAAAAAAAAAAA
secret_key: aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa
default_project_id: aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa
default_region: fr-par
default_zone: fr-par-1
`

const legacyDefaultProfileConfig = `default_region: fr-par
default_zone: fr-par-1
profiles:
  default:
    access_key: SCWAAAAAAAAAAAAAAAAA
    secret_key: aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa
    default_project_id: aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa
`

const activeProfileConfig = `active_profile: prod
profiles:
  prod:
    access_key: SCWCCCCCCCCCCCCCCCCC
    secret_key: cccccccc-cccc-cccc-cccc-cccccccccccc
    default_project_id: cccccccc-cccc-cccc-cccc-cccccccccccc
    default_region: nl-ams
    default_zone: nl-ams-1
`

func unsetEnvForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		old, had := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unsetting %s: %v", key, err)
		}
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func TestCreateValidScalewayProfile(t *testing.T) {
	tests := []struct {
		name           string
		configYAML     string
		missingConfig  bool
		environment    map[string]string
		expectedConfig testProfile
		wantErrContain []string
	}{
		{
			name: "env only without config path",
			environment: map[string]string{
				"SCW_ACCESS_KEY":         "SCWBBBBBBBBBBBBBBBBB",
				"SCW_SECRET_KEY":         "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				"SCW_DEFAULT_PROJECT_ID": "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				"SCW_DEFAULT_REGION":     "fr-par",
				"SCW_DEFAULT_ZONE":       "fr-par-1",
			},
			expectedConfig: testProfile{
				AccessKey:        "SCWBBBBBBBBBBBBBBBBB",
				SecretKey:        "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				DefaultProjectID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				DefaultRegion:    "fr-par",
				DefaultZone:      "fr-par-1",
			},
		},
		{
			name:          "env only with nonexistent config file",
			missingConfig: true,
			environment: map[string]string{
				"SCW_ACCESS_KEY":         "SCWBBBBBBBBBBBBBBBBB",
				"SCW_SECRET_KEY":         "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				"SCW_DEFAULT_PROJECT_ID": "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
			},
			expectedConfig: testProfile{
				AccessKey:        "SCWBBBBBBBBBBBBBBBBB",
				SecretKey:        "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				DefaultProjectID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
			},
		},
		{
			name:       "root profile in config",
			configYAML: rootProfileConfig,
			expectedConfig: testProfile{
				AccessKey:        "SCWAAAAAAAAAAAAAAAAA",
				SecretKey:        "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				DefaultProjectID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				DefaultRegion:    "fr-par",
				DefaultZone:      "fr-par-1",
			},
		},
		{
			name:       "legacy profiles.default",
			configYAML: legacyDefaultProfileConfig,
			environment: map[string]string{
				"SCW_PROFILE": "default",
			},
			expectedConfig: testProfile{
				AccessKey:        "SCWAAAAAAAAAAAAAAAAA",
				SecretKey:        "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				DefaultProjectID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				DefaultRegion:    "fr-par",
				DefaultZone:      "fr-par-1",
			},
		},
		{
			name:       "named profile via active_profile",
			configYAML: activeProfileConfig,
			expectedConfig: testProfile{
				AccessKey:        "SCWCCCCCCCCCCCCCCCCC",
				SecretKey:        "cccccccc-cccc-cccc-cccc-cccccccccccc",
				DefaultProjectID: "cccccccc-cccc-cccc-cccc-cccccccccccc",
				DefaultRegion:    "nl-ams",
				DefaultZone:      "nl-ams-1",
			},
		},
		{
			name:       "environment overrides profile",
			configYAML: rootProfileConfig,
			environment: map[string]string{
				"SCW_DEFAULT_PROJECT_ID": "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				"SCW_DEFAULT_REGION":     "nl-ams",
			},
			expectedConfig: testProfile{
				AccessKey:        "SCWAAAAAAAAAAAAAAAAA",
				SecretKey:        "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				DefaultProjectID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				DefaultRegion:    "nl-ams",
				DefaultZone:      "fr-par-1",
			},
		},
		{
			name:       "missing profile",
			configYAML: rootProfileConfig,
			environment: map[string]string{
				"SCW_PROFILE": "does-not-exist",
			},
			wantErrContain: []string{"could not find Scaleway profile", "does-not-exist"},
		},
		{
			name:           "missing credentials",
			missingConfig:  true,
			wantErrContain: []string{"SCW_ACCESS_KEY", "SCW_SECRET_KEY", "SCW_DEFAULT_PROJECT_ID"},
		},
		{
			name:          "REDACTED profile",
			missingConfig: true,
			environment: map[string]string{
				"SCW_PROFILE": "REDACTED",
			},
			expectedConfig: testProfile{},
		},
		{
			name:          "profile set with missing config file",
			missingConfig: true,
			environment: map[string]string{
				"SCW_PROFILE": "prod",
			},
			wantErrContain: []string{"loading Scaleway config file"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			unsetEnvForTest(t,
				"SCW_PROFILE",
				"SCW_CONFIG_PATH",
				"SCW_ACCESS_KEY",
				"SCW_SECRET_KEY",
				"SCW_TOKEN",
				"SCW_DEFAULT_PROJECT_ID",
				"SCW_DEFAULT_ORGANIZATION_ID",
				"SCW_DEFAULT_REGION",
				"SCW_DEFAULT_ZONE",
				"SCW_API_URL",
				"SCW_S3_ENDPOINT",
				"SCW_S3_USE_PATH_STYLE",
				"SCW_INSECURE",
				"SCW_USER_AGENT",
				"SCW_CACHE_DIR",
				"SCW_REGION",
				"SCW_ORGANIZATION",
				"SCW_TLSVERIFY",
				"SCALEWAY_ACCESS_KEY",
				"SCALEWAY_SECRET_KEY",
				"SCALEWAY_TOKEN",
				"SCALEWAY_REGION",
				"SCALEWAY_ORGANIZATION",
			)
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())

			if test.configYAML != "" {
				configPath := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(configPath, []byte(test.configYAML), 0o600); err != nil {
					t.Fatalf("writing config file: %v", err)
				}
				t.Setenv("SCW_CONFIG_PATH", configPath)
			}
			if test.missingConfig {
				t.Setenv("SCW_CONFIG_PATH", filepath.Join(t.TempDir(), "missing.yaml"))
			}
			for k, v := range test.environment {
				t.Setenv(k, v)
			}

			actualProfile, err := CreateValidScalewayProfile()
			if len(test.wantErrContain) > 0 {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", test.wantErrContain)
				}
				for _, want := range test.wantErrContain {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err.Error(), want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if actualProfile == nil {
				t.Fatalf("expected non-nil profile")
			}

			actualConfig := testProfile{
				AccessKey:        fi.ValueOf(actualProfile.AccessKey),
				SecretKey:        fi.ValueOf(actualProfile.SecretKey),
				DefaultProjectID: fi.ValueOf(actualProfile.DefaultProjectID),
				DefaultRegion:    fi.ValueOf(actualProfile.DefaultRegion),
				DefaultZone:      fi.ValueOf(actualProfile.DefaultZone),
			}
			if actualConfig != test.expectedConfig {
				t.Errorf("config differs, expected %+v, got %+v", test.expectedConfig, actualConfig)
			}
		})
	}
}
