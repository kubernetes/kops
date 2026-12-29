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

package etcdmanager

import (
	"testing"

	v1 "k8s.io/api/core/v1"
)

func TestApplyEtcdGuardrailEnv_Defaults(t *testing.T) {
	got := applyEtcdGuardrailEnv(nil)
	want := map[string]string{
		"ETCD_QUOTA_BACKEND_BYTES":       DefaultEtcdQuotaBackendBytes,
		"ETCD_AUTO_COMPACTION_MODE":      DefaultEtcdAutoCompactionMode,
		"ETCD_AUTO_COMPACTION_RETENTION": DefaultEtcdAutoCompactionRetention,
		"ETCD_SNAPSHOT_COUNT":            DefaultEtcdSnapshotCount,
	}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(want))
	}
	for _, e := range got {
		if w, ok := want[e.Name]; !ok || e.Value != w {
			t.Errorf("env %s = %q, want %q", e.Name, e.Value, w)
		}
	}
}

func TestApplyEtcdGuardrailEnv_PreservesUserOverrides(t *testing.T) {
	custom := []v1.EnvVar{
		{Name: "ETCD_QUOTA_BACKEND_BYTES", Value: "17179869184"},
		{Name: "ETCD_AUTO_COMPACTION_MODE", Value: "revision"},
		{Name: "ETCD_AUTO_COMPACTION_RETENTION", Value: "1000"},
		{Name: "ETCD_SNAPSHOT_COUNT", Value: "50000"},
	}
	got := applyEtcdGuardrailEnv(custom)
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4", len(got))
	}
	for i := range custom {
		if got[i] != custom[i] {
			t.Errorf("got[%d] = %+v, want %+v", i, got[i], custom[i])
		}
	}
}
