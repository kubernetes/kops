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
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"k8s.io/kops/cloudmock/aws/mockec2"
	"k8s.io/kops/cloudmock/aws/mockelbv2"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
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
