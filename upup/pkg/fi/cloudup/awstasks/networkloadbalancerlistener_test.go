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

package awstasks

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"k8s.io/kops/cloudmock/aws/mockec2"
	"k8s.io/kops/cloudmock/aws/mockelbv2"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/assets"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
	"k8s.io/kops/util/pkg/vfs"
)

// TestNetworkLoadBalancerListenerTLSChange verifies that a change of the certificate or of the security
// policy of an existing TLS listener modifies the listener in place, instead of deleting it and creating
// a new one, and that a change of the target group still replaces the listener.
func TestNetworkLoadBalancerListenerTLSChange(t *testing.T) {
	ctx := context.TODO()

	cloud := awsup.BuildMockAWSCloud("us-east-1", "abc")
	c := &mockec2.MockEC2{}
	cloud.MockEC2 = c
	cloud.MockELBV2 = &mockelbv2.MockELBV2{EC2: c}

	// Pre-create the load balancer and the target groups
	lb, err := cloud.ELBV2().CreateLoadBalancer(ctx, &elbv2.CreateLoadBalancerInput{
		Name: aws.String("nlb1"),
		Type: elbv2types.LoadBalancerTypeEnumNetwork,
	})
	if err != nil {
		t.Fatalf("error creating test load balancer: %v", err)
	}
	loadBalancerARN := aws.ToString(lb.LoadBalancers[0].LoadBalancerArn)
	targetGroupARNs := map[string]*string{}
	for _, name := range []string{"tg1", "tg2"} {
		tg, err := cloud.ELBV2().CreateTargetGroup(ctx, &elbv2.CreateTargetGroupInput{
			Name:     aws.String(name),
			Port:     aws.Int32(443),
			Protocol: elbv2types.ProtocolEnumTls,
		})
		if err != nil {
			t.Fatalf("error creating test target group: %v", err)
		}
		targetGroupARNs[name] = tg.TargetGroups[0].TargetGroupArn
	}

	const (
		certificate1 = "arn:aws-test:acm:us-test-1:000000000000:certificate/123456789012-1234-1234-1234-12345678"
		certificate2 = "arn:aws-test:acm:us-test-1:000000000000:certificate/123456789012-1234-1234-1234-87654321"
		policy1      = "ELBSecurityPolicy-2016-08"
		policy2      = "ELBSecurityPolicy-TLS13-1-2-Res-PQ-2025-09"
		policy3      = "ELBSecurityPolicy-TLS13-1-3-PQ-2025-09"
	)

	// We define a function so we can rebuild the tasks, because we modify in-place when running
	buildTasks := func(targetGroup, certificate, sslPolicy string) map[string]fi.CloudupTask {
		// The load balancer and the target group already exist, so their tasks only carry the ARNs.
		nlb1 := &NetworkLoadBalancer{
			Name:            s("nlb1"),
			Lifecycle:       fi.LifecycleIgnore,
			loadBalancerArn: loadBalancerARN,
		}
		tg := &TargetGroup{
			Name:      s(targetGroup),
			Lifecycle: fi.LifecycleIgnore,
			ARN:       targetGroupARNs[targetGroup],
		}
		listener1 := &NetworkLoadBalancerListener{
			Name:                s("listener1"),
			Lifecycle:           fi.LifecycleSync,
			NetworkLoadBalancer: nlb1,
			Port:                443,
			TargetGroup:         tg,
			SSLCertificateID:    certificate,
			SSLPolicy:           sslPolicy,
		}
		return map[string]fi.CloudupTask{
			"nlb1":      nlb1,
			"tg":        tg,
			"listener1": listener1,
		}
	}

	// A listener that was deleted and created again has a different ARN.
	steps := []struct {
		name        string
		targetGroup string
		certificate string
		sslPolicy   string
		replaced    bool
	}{
		{name: "create", targetGroup: "tg1", certificate: certificate1, sslPolicy: policy1, replaced: true},
		{name: "security policy", targetGroup: "tg1", certificate: certificate1, sslPolicy: policy2},
		{name: "certificate", targetGroup: "tg1", certificate: certificate2, sslPolicy: policy2},
		{name: "certificate and security policy", targetGroup: "tg1", certificate: certificate1, sslPolicy: policy3},
		{name: "target group", targetGroup: "tg2", certificate: certificate1, sslPolicy: policy3, replaced: true},
		{name: "target group and certificate", targetGroup: "tg1", certificate: certificate2, sslPolicy: policy3, replaced: true},
	}
	previousARN := ""
	for _, step := range steps {
		runTasks(t, cloud, buildTasks(step.targetGroup, step.certificate, step.sslPolicy))

		response, err := cloud.ELBV2().DescribeListeners(ctx, &elbv2.DescribeListenersInput{
			LoadBalancerArn: aws.String(loadBalancerARN),
		})
		if err != nil {
			t.Fatalf("%s: error describing listeners: %v", step.name, err)
		}
		if len(response.Listeners) != 1 {
			t.Fatalf("%s: expected one listener, but got %d", step.name, len(response.Listeners))
		}
		listener := response.Listeners[0]

		if listener.Protocol != elbv2types.ProtocolEnumTls {
			t.Errorf("%s: expected protocol %q, but got %q", step.name, elbv2types.ProtocolEnumTls, listener.Protocol)
		}
		// A listener has exactly one default certificate.
		if len(listener.Certificates) != 1 {
			t.Fatalf("%s: expected one certificate, but got %d", step.name, len(listener.Certificates))
		}
		if actual := aws.ToString(listener.Certificates[0].CertificateArn); actual != step.certificate {
			t.Errorf("%s: expected certificate %q, but got %q", step.name, step.certificate, actual)
		}
		if actual := aws.ToString(listener.SslPolicy); actual != step.sslPolicy {
			t.Errorf("%s: expected security policy %q, but got %q", step.name, step.sslPolicy, actual)
		}
		if actual := aws.ToString(listener.DefaultActions[0].TargetGroupArn); actual != aws.ToString(targetGroupARNs[step.targetGroup]) {
			t.Errorf("%s: expected target group %q, but got %q", step.name, aws.ToString(targetGroupARNs[step.targetGroup]), actual)
		}
		if replaced := aws.ToString(listener.ListenerArn) != previousARN; replaced != step.replaced {
			t.Errorf("%s: expected listener replaced to be %v, but the listener went from %q to %q", step.name, step.replaced, previousARN, aws.ToString(listener.ListenerArn))
		}
		previousARN = aws.ToString(listener.ListenerArn)

		checkNoChanges(t, ctx, cloud, buildTasks(step.targetGroup, step.certificate, step.sslPolicy))
	}
}

// TestNetworkLoadBalancerListenerRemoval verifies that a listener that leaves the model is deleted
// from the load balancer, together with the security group rule that allowed traffic to it.
func TestNetworkLoadBalancerListenerRemoval(t *testing.T) {
	ctx := context.TODO()

	cloud := awsup.BuildMockAWSCloud("us-east-1", "abc")
	c := &mockec2.MockEC2{}
	cloud.MockEC2 = c
	elb := &mockelbv2.MockELBV2{EC2: c}
	cloud.MockELBV2 = elb

	// The load balancer task reads the subnets of the cluster to choose its IP address type.
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			Networking: kops.NetworkingSpec{
				Subnets: []kops.ClusterSubnetSpec{{Name: "subnet1"}},
			},
		},
	}
	run := func(target fi.CloudupTarget, tasks map[string]fi.CloudupTask) {
		t.Helper()
		c, err := fi.NewCloudupContext(ctx, fi.DeletionProcessingModeDeleteIncludingDeferred, target, cluster, cloud, nil, nil, nil, tasks)
		if err != nil {
			t.Fatalf("error building context: %v", err)
		}
		if err := c.RunTasks(testRunTasksOptions); err != nil {
			t.Fatalf("unexpected error during Run: %v", err)
		}
	}
	apply := func(tasks map[string]fi.CloudupTask) {
		t.Helper()
		run(&awsup.AWSAPITarget{Cloud: cloud}, tasks)
	}

	// We define a function so we can rebuild the tasks, because we modify in-place when running
	buildTasks := func(ports ...int32) map[string]fi.CloudupTask {
		vpc1 := &VPC{
			Name:      s("vpc1"),
			Lifecycle: fi.LifecycleSync,
			CIDR:      s("172.20.0.0/16"),
			Tags:      map[string]string{"Name": "vpc1"},
		}
		subnet1 := &Subnet{
			Name:      s("subnet1"),
			ShortName: s("subnet1"),
			Lifecycle: fi.LifecycleSync,
			VPC:       vpc1,
			CIDR:      s("172.20.1.0/24"),
			Tags:      map[string]string{"Name": "subnet1"},
		}
		sg1 := &SecurityGroup{
			Name:             s("sg1"),
			Lifecycle:        fi.LifecycleSync,
			Description:      s("Description"),
			VPC:              vpc1,
			RemoveExtraRules: []string{"port=443", "port=8443"},
			Tags:             map[string]string{"Name": "sg1"},
		}
		nlb1 := &NetworkLoadBalancer{
			Name:                 s("nlb1"),
			Lifecycle:            fi.LifecycleSync,
			LoadBalancerBaseName: s("nlb1"),
			SecurityGroups:       []*SecurityGroup{sg1},
			SubnetMappings:       []*SubnetMapping{{Subnet: subnet1}},
			Scheme:               elbv2types.LoadBalancerSchemeEnumInternetFacing,
			Type:                 elbv2types.LoadBalancerTypeEnumNetwork,
			VPC:                  vpc1,
			Tags:                 map[string]string{"Name": "nlb1"},
			AccessLog:            &NetworkLoadBalancerAccessLog{Enabled: new(false)},
		}
		tg1 := &TargetGroup{
			Name:                s("tg1"),
			Lifecycle:           fi.LifecycleSync,
			VPC:                 vpc1,
			Tags:                map[string]string{"Name": "tg1"},
			Protocol:            elbv2types.ProtocolEnumTcp,
			Port:                new(int32(443)),
			Interval:            new(int32(10)),
			HealthyThreshold:    new(int32(2)),
			UnhealthyThreshold:  new(int32(2)),
			HealthCheckProtocol: elbv2types.ProtocolEnumTcp,
			Shared:              new(false),
		}

		tasks := map[string]fi.CloudupTask{
			"vpc1":    vpc1,
			"subnet1": subnet1,
			"sg1":     sg1,
			"nlb1":    nlb1,
			"tg1":     tg1,
		}
		for _, port := range ports {
			name := fmt.Sprintf("listener-%d", port)
			tasks[name] = &NetworkLoadBalancerListener{
				Name:                s(name),
				Lifecycle:           fi.LifecycleSync,
				NetworkLoadBalancer: nlb1,
				Port:                int(port),
				TargetGroup:         tg1,
			}
			tasks[name+"-rule"] = &SecurityGroupRule{
				Name:          s(name + "-rule"),
				Lifecycle:     fi.LifecycleSync,
				SecurityGroup: sg1,
				CIDR:          s("0.0.0.0/0"),
				Protocol:      s("tcp"),
				FromPort:      new(port),
				ToPort:        new(port),
			}
		}
		return tasks
	}

	listenerPorts := func() []int32 {
		var ports []int32
		for arn := range elb.Listeners {
			response, err := elb.DescribeListeners(ctx, &elbv2.DescribeListenersInput{ListenerArns: []string{arn}})
			if err != nil {
				t.Fatalf("error describing listener %q: %v", arn, err)
			}
			for _, l := range response.Listeners {
				ports = append(ports, aws.ToInt32(l.Port))
			}
		}
		slices.Sort(ports)
		return ports
	}
	rulePorts := func() []int32 {
		var ports []int32
		for _, r := range c.SecurityGroupRules {
			ports = append(ports, aws.ToInt32(r.FromPort))
		}
		slices.Sort(ports)
		return ports
	}

	// Create the load balancer with a secondary listener, as for a cluster with a custom certificate.
	apply(buildTasks(443, 8443))
	if got, want := listenerPorts(), []int32{443, 8443}; !slices.Equal(got, want) {
		t.Fatalf("listener ports after create: got %v, want %v", got, want)
	}
	if got, want := rulePorts(), []int32{443, 8443}; !slices.Equal(got, want) {
		t.Fatalf("security group rule ports after create: got %v, want %v", got, want)
	}

	// Remove the secondary listener from the model.
	apply(buildTasks(443))
	if got, want := listenerPorts(), []int32{443}; !slices.Equal(got, want) {
		t.Errorf("listener ports after removal: got %v, want %v", got, want)
	}
	if got, want := rulePorts(), []int32{443}; !slices.Equal(got, want) {
		t.Errorf("security group rule ports after removal: got %v, want %v", got, want)
	}

	// A subsequent run sees no changes.
	tasks := buildTasks(443)
	dryRun := fi.NewCloudupDryRunTarget(assets.NewAssetBuilder(vfs.Context, cluster.Spec.Assets, false), true, os.Stderr)
	run(dryRun, tasks)
	if dryRun.HasChanges() {
		var b bytes.Buffer
		if err := dryRun.PrintReport(tasks, &b); err != nil {
			t.Fatalf("error building report: %v", err)
		}
		t.Errorf("target had changes after executing: %v", b.String())
	}
}
