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

package awsmodel

import (
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/pkg/model/iam"
	"k8s.io/kops/pkg/testutils"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/awstasks"
)

func TestChooseBestSubnetForELBWhenUpdatingOnlyNodes(t *testing.T) {
	subnets := []*kops.ClusterSubnetSpec{
		{Name: "a-nodes", Zone: "us-test-1a", Type: kops.SubnetTypePrivate},
		{Name: "b-control-plane", Zone: "us-test-1a", Type: kops.SubnetTypePrivate},
	}
	controlPlane := &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "control-plane"},
		Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane, Subnets: []string{"b-control-plane"}},
	}
	nodes := &kops.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
		Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode, Subnets: []string{"a-nodes"}},
	}

	b := &APILoadBalancerBuilder{
		AWSModelContext: &AWSModelContext{
			KopsModelContext: &model.KopsModelContext{
				AllInstanceGroups: []*kops.InstanceGroup{controlPlane, nodes},
				InstanceGroups:    []*kops.InstanceGroup{nodes},
			},
		},
	}
	if subnet := b.chooseBestSubnetForELB("us-test-1a", subnets); subnet.Name != "b-control-plane" {
		t.Errorf("expected the subnet of the control plane %q, but got %q", "b-control-plane", subnet.Name)
	}
}

func TestAPILoadBalancerSSLPolicy(t *testing.T) {
	const certificate = "arn:aws-test:acm:us-test-1:000000000000:certificate/123456789012-1234-1234-1234-12345678"

	grid := []struct {
		name      string
		sslPolicy *string
		expected  string
	}{
		{
			name:     "default",
			expected: "ELBSecurityPolicy-TLS13-1-2-Res-PQ-2025-09",
		},
		{
			name:      "override",
			sslPolicy: new("ELBSecurityPolicy-TLS13-1-3-PQ-2025-09"),
			expected:  "ELBSecurityPolicy-TLS13-1-3-PQ-2025-09",
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			cluster := testutils.BuildMinimalClusterAWS("minimal.example.com")
			cluster.Spec.API.LoadBalancer = &kops.LoadBalancerAccessSpec{
				Type:           kops.LoadBalancerTypePublic,
				Class:          kops.LoadBalancerClassNetwork,
				SSLCertificate: certificate,
				SSLPolicy:      g.sslPolicy,
			}
			controlPlane := &kops.InstanceGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "control-plane-us-test-1a"},
				Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane, Subnets: []string{"subnet-us-test-1a"}},
			}

			b := &APILoadBalancerBuilder{
				AWSModelContext: &AWSModelContext{
					KopsModelContext: &model.KopsModelContext{
						IAMModelContext:   iam.IAMModelContext{Cluster: cluster},
						AllInstanceGroups: []*kops.InstanceGroup{controlPlane},
						InstanceGroups:    []*kops.InstanceGroup{controlPlane},
					},
				},
			}
			c := &fi.CloudupModelBuilderContext{Tasks: make(map[string]fi.CloudupTask)}
			if err := b.Build(c); err != nil {
				t.Fatalf("unexpected error from Build: %v", err)
			}

			// Only the listener that terminates TLS with the certificate has a security policy.
			policies := map[int]string{}
			for _, task := range c.Tasks {
				if listener, ok := task.(*awstasks.NetworkLoadBalancerListener); ok {
					policies[listener.Port] = listener.SSLPolicy
				}
			}
			expected := map[int]string{443: g.expected, 8443: ""}
			if !reflect.DeepEqual(policies, expected) {
				t.Errorf("expected listener security policies %v, but got %v", expected, policies)
			}
		})
	}
}

// TestAPILoadBalancerRemovesExtraRulesOfSecondaryListener verifies that the rules on port 8443 of
// the load balancer security group are in scope for removal with and without a custom certificate,
// so that they are removed together with the secondary listener.
func TestAPILoadBalancerRemovesExtraRulesOfSecondaryListener(t *testing.T) {
	for _, sslCertificate := range []string{"arn:aws-test:acm:us-test-1:000000000000:certificate/123456789012-1234-1234-1234-12345678", ""} {
		cluster := testutils.BuildMinimalClusterAWS("minimal.example.com")
		cluster.Spec.API.LoadBalancer = &kops.LoadBalancerAccessSpec{
			Type:           kops.LoadBalancerTypePublic,
			SSLCertificate: sslCertificate,
		}
		controlPlane := &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "control-plane"},
			Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane, Subnets: []string{"subnet-us-test-1a"}},
		}

		b := &APILoadBalancerBuilder{
			AWSModelContext: &AWSModelContext{
				KopsModelContext: &model.KopsModelContext{
					IAMModelContext:   iam.IAMModelContext{Cluster: cluster},
					AllInstanceGroups: []*kops.InstanceGroup{controlPlane},
					InstanceGroups:    []*kops.InstanceGroup{controlPlane},
				},
			},
		}
		c := &fi.CloudupModelBuilderContext{Tasks: make(map[string]fi.CloudupTask)}
		if err := b.Build(c); err != nil {
			t.Fatalf("error building the model: %v", err)
		}

		sg, ok := c.Tasks["SecurityGroup/"+b.ELBSecurityGroupName("api")].(*awstasks.SecurityGroup)
		if !ok {
			t.Fatalf("security group of the load balancer not found in tasks")
		}
		if !slices.Contains(sg.RemoveExtraRules, "port=8443") {
			t.Errorf("sslCertificate %q: RemoveExtraRules %v does not have port=8443", sslCertificate, sg.RemoveExtraRules)
		}
	}
}
