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
	v1 "k8s.io/api/core/v1"
)

const (
	// AnnotationEtcdGuardrails enables default 8 GiB quota and periodic auto-compaction env vars.
	AnnotationEtcdGuardrails = "kops.k8s.io/etcd-guardrails"
	// DefaultEtcdQuotaBackendBytes sets an 8 GiB backend quota instead of etcd's 2 GiB default.
	DefaultEtcdQuotaBackendBytes = "8589934592"
	// DefaultEtcdAutoCompactionMode enables periodic MVCC compaction.
	DefaultEtcdAutoCompactionMode = "periodic"
	// DefaultEtcdAutoCompactionRetention retains 1 hour of MVCC history before auto-compaction.
	DefaultEtcdAutoCompactionRetention = "1h"
	// DefaultEtcdSnapshotCount triggers periodic Raft snapshots to bound WAL growth.
	DefaultEtcdSnapshotCount = "10000"
)

// defaultEtcdGuardrailEnv returns production-safe etcd-manager env defaults
// that prevent silent 2 GiB NOSPACE alarms and unbounded MVCC growth.
func defaultEtcdGuardrailEnv() []v1.EnvVar {
	return []v1.EnvVar{
		{Name: "ETCD_QUOTA_BACKEND_BYTES", Value: DefaultEtcdQuotaBackendBytes},
		{Name: "ETCD_AUTO_COMPACTION_MODE", Value: DefaultEtcdAutoCompactionMode},
		{Name: "ETCD_AUTO_COMPACTION_RETENTION", Value: DefaultEtcdAutoCompactionRetention},
		{Name: "ETCD_SNAPSHOT_COUNT", Value: DefaultEtcdSnapshotCount},
	}
}

// applyEtcdGuardrailEnv appends any missing guardrail env vars to existing
// without overriding values already set by the cluster spec or user overrides.
func applyEtcdGuardrailEnv(existing []v1.EnvVar) []v1.EnvVar {
	present := make(map[string]struct{}, len(existing))
	for _, e := range existing {
		present[e.Name] = struct{}{}
	}
	out := append([]v1.EnvVar(nil), existing...)
	for _, def := range defaultEtcdGuardrailEnv() {
		if _, ok := present[def.Name]; !ok {
			out = append(out, def)
		}
	}
	return out
}
