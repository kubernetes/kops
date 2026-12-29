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

import "sort"

// EtcdMemberMetrics captures live storage metrics for one etcd member.
type EtcdMemberMetrics struct {
	Name        string
	IsLeader    bool
	DBSizeBytes int64
	InUseBytes  int64
	QuotaBytes  int64
	VolumeBytes int64
}

// EtcdHealthPolicy defines thresholds for automated online defragmentation
// and cloud block-disk expansion.
type EtcdHealthPolicy struct {
	DefragQuotaRatio        float64
	DefragFragmentationMin  float64
	DiskExpandRatio         float64
}

// DefaultEtcdHealthPolicy returns production-safe etcd storage guardrails.
func DefaultEtcdHealthPolicy() EtcdHealthPolicy {
	return EtcdHealthPolicy{
		DefragQuotaRatio:       0.70,
		DefragFragmentationMin: 0.40,
		DiskExpandRatio:        0.75,
	}
}

// DefragDecision reports recommended maintenance actions for a member.
type DefragDecision struct {
	Member           string
	IsLeader         bool
	NeedsDefrag      bool
	NeedsDiskExpand  bool
	Reason           string
}

// PlanEtcdMaintenance evaluates all etcd members and returns maintenance decisions
// ordered followers-first (leader last) so rolling online defragmentation never
// disrupts Raft quorum.
func PlanEtcdMaintenance(members []EtcdMemberMetrics, policy EtcdHealthPolicy) []DefragDecision {
	if policy.DefragQuotaRatio <= 0 {
		policy = DefaultEtcdHealthPolicy()
	}
	var out []DefragDecision
	for _, m := range members {
		d := DefragDecision{Member: m.Name, IsLeader: m.IsLeader}
		if m.QuotaBytes > 0 && float64(m.DBSizeBytes)/float64(m.QuotaBytes) >= policy.DefragQuotaRatio {
			d.NeedsDefrag = true
			d.Reason = "quota_ratio"
		} else if m.DBSizeBytes > 0 && m.InUseBytes >= 0 {
			frag := float64(m.DBSizeBytes-m.InUseBytes) / float64(m.DBSizeBytes)
			if frag >= policy.DefragFragmentationMin {
				d.NeedsDefrag = true
				d.Reason = "fragmentation"
			}
		}
		if m.VolumeBytes > 0 && float64(m.DBSizeBytes)/float64(m.VolumeBytes) >= policy.DiskExpandRatio {
			d.NeedsDiskExpand = true
		}
		if d.NeedsDefrag || d.NeedsDiskExpand {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsLeader != out[j].IsLeader {
			return !out[i].IsLeader
		}
		return out[i].Member < out[j].Member
	})
	return out
}
