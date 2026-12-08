/*
Copyright 2020 The Kubernetes Authors.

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

package azuremodel

import (
	"reflect"
	"testing"
)

func TestCloudTagsForInstanceGroup(t *testing.T) {
	c := newTestAzureModelContext()
	c.Cluster.Spec.CloudLabels = map[string]string{
		"cluster_label_key": "cluster_label_value",
		"test_label":        "from_cluster",
	}
	ig := c.InstanceGroups[0]
	ig.Spec.CloudLabels = map[string]string{
		"ig_label_key": "ig_label_value",
		"test_label":   "from_ig",
	}
	// Same tag name as the tag generated for the "dedicated" taint, which wins.
	ig.Spec.CloudLabels["k8s.io/cluster-autoscaler/node-template/taint/dedicated"] = "user:NoSchedule"
	// Same tag name as the role tag, which wins.
	ig.Spec.CloudLabels["k8s.io/role_node"] = "user"
	// Same tag name once "/" is replaced, so the IG label wins.
	c.Cluster.Spec.CloudLabels["team/name"] = "from_cluster"
	ig.Spec.CloudLabels["team_name"] = "from_ig"
	ig.Spec.NodeLabels = map[string]string{
		"node_label/key": "node_label_value",
	}
	ig.Spec.Taints = []string{
		"nvidia.com/gpu=present:NoSchedule",
		"dedicated:NoExecute",
		"example.com/my_taint=value:PreferNoSchedule",
		// No effect: not a valid taint, skipped.
		"taint_key=taint_value",
	}

	actual := c.CloudTagsForInstanceGroup(c.InstanceGroups[0])
	expected := map[string]*string{
		"cluster_label_key":                    new("cluster_label_value"),
		"ig_label_key":                         new("ig_label_value"),
		"test_label":                           new("from_ig"),
		"team_name":                            new("from_ig"),
		"k8s.io_cluster_node-template_label_0": new("node_label/key=node_label_value"),
		"k8s.io_cluster-autoscaler_node-template_taint_nvidia.com_gpu":        new("present:NoSchedule"),
		"k8s.io_cluster-autoscaler_node-template_taint_dedicated":             new(":NoExecute"),
		"k8s.io_cluster-autoscaler_node-template_taint_example.com_my~2taint": new("value:PreferNoSchedule"),
		"k8s.io_role_node":          new("1"),
		"kops.k8s.io_instancegroup": new("nodes"),
		"KubernetesCluster":         new("testcluster.test.com"),
	}

	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("expected tags %+v, but got %+v", expected, actual)
	}
}
