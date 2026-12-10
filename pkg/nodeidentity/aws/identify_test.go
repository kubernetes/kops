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

package aws

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeEC2Client struct {
	calls atomic.Int32
	fn    func(ctx context.Context, params *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error)
}

func (f *fakeEC2Client) DescribeInstances(ctx context.Context, params *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.calls.Add(1)
	return f.fn(ctx, params)
}

func makeRunningInstanceOutput(instanceID string) *ec2.DescribeInstancesOutput {
	return &ec2.DescribeInstancesOutput{
		Reservations: []ec2types.Reservation{
			{
				Instances: []ec2types.Instance{
					{
						InstanceId:        aws.String(instanceID),
						InstanceLifecycle: ec2types.InstanceLifecycleTypeSpot,
						State: &ec2types.InstanceState{
							Name: ec2types.InstanceStateNameRunning,
						},
						Tags: []ec2types.Tag{
							{
								Key:   aws.String(ClusterAutoscalerNodeTemplateLabel + "workload"),
								Value: aws.String("batch"),
							},
						},
					},
				},
			},
		},
	}
}

func TestIdentifyNodeSingleflightCoalescing(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	fakeClient := &fakeEC2Client{
		fn: func(ctx context.Context, params *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error) {
			once.Do(func() { close(started) })
			<-release
			return makeRunningInstanceOutput(params.InstanceIds[0]), nil
		},
	}

	id := &nodeIdentifier{
		ec2Client:       fakeClient,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        cacheTTL,
		maxCacheEntries: maxCacheEntries,
		cacheEnabled:    true,
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-0123456789abcdef0"},
	}

	const goroutines = 10
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)

	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := id.IdentifyNode(context.Background(), node)
			if err != nil {
				errs <- err
				return
			}
			if info.InstanceID != "i-0123456789abcdef0" {
				errs <- fmt.Errorf("unexpected instanceID %q", info.InstanceID)
				return
			}
			if info.Labels["workload"] != "batch" {
				errs <- fmt.Errorf("missing workload label: %v", info.Labels)
				return
			}
			// Mutate returned map to ensure callers do not share mutable state under -race.
			info.Labels["mutated"] = "true"
		}()
	}

	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("IdentifyNode() error: %v", err)
	}
	if got := fakeClient.calls.Load(); got != 1 {
		t.Fatalf("DescribeInstances calls = %d, want 1", got)
	}
}

func TestIdentifyNodeCacheHitAndBoundedCapacity(t *testing.T) {
	fakeClient := &fakeEC2Client{
		fn: func(ctx context.Context, params *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error) {
			return makeRunningInstanceOutput(params.InstanceIds[0]), nil
		},
	}

	id := &nodeIdentifier{
		ec2Client:       fakeClient,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        time.Minute,
		maxCacheEntries: 2,
		cacheEnabled:    true,
	}

	node1 := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-1"},
	}

	info1, err := id.IdentifyNode(context.Background(), node1)
	if err != nil {
		t.Fatalf("first IdentifyNode() error = %v", err)
	}
	info1.Labels["mutated"] = "yes"

	info2, err := id.IdentifyNode(context.Background(), node1)
	if err != nil {
		t.Fatalf("second IdentifyNode() error = %v", err)
	}
	if got := fakeClient.calls.Load(); got != 1 {
		t.Fatalf("DescribeInstances calls = %d, want 1 on cache hit", got)
	}
	if _, found := info2.Labels["mutated"]; found {
		t.Fatalf("cached labels were mutated by caller: %v", info2.Labels)
	}

	// Insert two more distinct instances to exceed maxCacheEntries=2 and verify cache size stays bounded.
	for _, suffix := range []string{"i-2", "i-3"} {
		n := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-" + suffix},
			Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-1a/" + suffix},
		}
		if _, err := id.IdentifyNode(context.Background(), n); err != nil {
			t.Fatalf("IdentifyNode(%s) error = %v", suffix, err)
		}
	}

	id.cacheMu.Lock()
	cacheLen := len(id.cache)
	id.cacheMu.Unlock()
	if cacheLen > 2 {
		t.Fatalf("cache size = %d, want <= 2", cacheLen)
	}
}

func TestIdentifyNodeInvalidProviderID(t *testing.T) {
	fakeClient := &fakeEC2Client{
		fn: func(ctx context.Context, params *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error) {
			t.Fatal("DescribeInstances should not be called for invalid providerID")
			return nil, nil
		},
	}

	id := &nodeIdentifier{
		ec2Client:       fakeClient,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        cacheTTL,
		maxCacheEntries: maxCacheEntries,
		cacheEnabled:    true,
	}

	invalidIDs := []string{
		"",
		"gce://project/zone/instance",
		"aws:///only-two-parts",
		"aws:///us-east-1a/",
	}
	for _, pid := range invalidIDs {
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-node"},
			Spec:       corev1.NodeSpec{ProviderID: pid},
		}
		if _, err := id.IdentifyNode(context.Background(), node); err == nil {
			t.Errorf("IdentifyNode(%q) error = nil, want error", pid)
		}
	}
	if got := fakeClient.calls.Load(); got != 0 {
		t.Fatalf("DescribeInstances calls = %d, want 0", got)
	}
}

func TestIdentifyNodeStoppedInstance(t *testing.T) {
	fakeClient := &fakeEC2Client{
		fn: func(ctx context.Context, params *ec2.DescribeInstancesInput) (*ec2.DescribeInstancesOutput, error) {
			return &ec2.DescribeInstancesOutput{
				Reservations: []ec2types.Reservation{
					{
						Instances: []ec2types.Instance{
							{
								InstanceId: aws.String(params.InstanceIds[0]),
								State: &ec2types.InstanceState{
									Name: ec2types.InstanceStateNameStopped,
								},
							},
						},
					},
				},
			}, nil
		},
	}

	id := &nodeIdentifier{
		ec2Client:       fakeClient,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        cacheTTL,
		maxCacheEntries: maxCacheEntries,
		cacheEnabled:    true,
	}

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "stopped-node"},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-stopped"},
	}

	if _, err := id.IdentifyNode(context.Background(), node); err == nil {
		t.Fatal("IdentifyNode() error = nil, want error for stopped instance")
	}

	id.cacheMu.Lock()
	cacheLen := len(id.cache)
	id.cacheMu.Unlock()
	if cacheLen != 0 {
		t.Fatalf("stopped instance should not be cached, cache size = %d", cacheLen)
	}
}
