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

import "testing"

func TestPlanEtcdMaintenance_FollowersFirstAndThresholds(t *testing.T) {
	const GiB = int64(1 << 30)
	members := []EtcdMemberMetrics{
		{Name: "etcd-2", IsLeader: true, DBSizeBytes: 7 * GiB, InUseBytes: 6 * GiB, QuotaBytes: 8 * GiB, VolumeBytes: 20 * GiB},
		{Name: "etcd-0", IsLeader: false, DBSizeBytes: 16 * GiB, InUseBytes: 1 * GiB, QuotaBytes: 8 * GiB, VolumeBytes: 20 * GiB},
		{Name: "etcd-1", IsLeader: false, DBSizeBytes: 1 * GiB, InUseBytes: 1 * GiB, QuotaBytes: 8 * GiB, VolumeBytes: 20 * GiB},
	}
	plan := PlanEtcdMaintenance(members, DefaultEtcdHealthPolicy())
	if len(plan) != 2 {
		t.Fatalf("len(plan) = %d, want 2 (%+v)", len(plan), plan)
	}
	if plan[0].Member != "etcd-0" || plan[0].IsLeader || !plan[0].NeedsDefrag || !plan[0].NeedsDiskExpand {
		t.Errorf("plan[0] = %+v, want follower etcd-0 needing defrag+expand", plan[0])
	}
	if plan[1].Member != "etcd-2" || !plan[1].IsLeader || !plan[1].NeedsDefrag || plan[1].NeedsDiskExpand {
		t.Errorf("plan[1] = %+v, want leader etcd-2 needing defrag only", plan[1])
	}
}
