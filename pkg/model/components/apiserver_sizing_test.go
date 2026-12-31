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

package components

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
)

func TestComputeAPIServerSizing(t *testing.T) {
	tests := []struct {
		nodes        int
		wantInflight int32
		wantMutating int32
	}{
		{50, 400, 200},
		{500, 800, 400},
		{2000, 1600, 800},
		{10000, 3000, 1500},
	}
	for _, tc := range tests {
		got := ComputeAPIServerSizing(tc.nodes)
		if got.MaxRequestsInflight != tc.wantInflight || got.MaxMutatingRequestsInflight != tc.wantMutating {
			t.Errorf("ComputeAPIServerSizing(%d) = %+v, want {%d, %d}",
				tc.nodes, got, tc.wantInflight, tc.wantMutating)
		}
	}
}

func TestApplyAPIServerAutoSizing_PreservesOverrides(t *testing.T) {
	cluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{AnnotationTargetNodes: "10000"},
		},
		Spec: kops.ClusterSpec{
			KubeAPIServer: &kops.KubeAPIServerConfig{
				MaxRequestsInflight: 5000,
			},
		},
	}
	ApplyAPIServerAutoSizing(cluster)
	if cluster.Spec.KubeAPIServer.MaxRequestsInflight != 5000 {
		t.Errorf("MaxRequestsInflight overwritten: got %d, want 5000", cluster.Spec.KubeAPIServer.MaxRequestsInflight)
	}
	if cluster.Spec.KubeAPIServer.MaxMutatingRequestsInflight != 1500 {
		t.Errorf("MaxMutatingRequestsInflight = %d, want 1500", cluster.Spec.KubeAPIServer.MaxMutatingRequestsInflight)
	}
}
