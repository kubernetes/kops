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

package controllers

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"google.golang.org/api/compute/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	fakek8s "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	kopsapi "k8s.io/kops/pkg/apis/kops/v1alpha2"
	ctrl "sigs.k8s.io/controller-runtime"
)

type fakeEC2ENI struct {
	out *ec2.DescribeNetworkInterfacesOutput
	err error
}

func (f *fakeEC2ENI) DescribeNetworkInterfaces(context.Context, *ec2.DescribeNetworkInterfacesInput, ...func(*ec2.Options)) (*ec2.DescribeNetworkInterfacesOutput, error) {
	return f.out, f.err
}

func TestAWSIPAMMalformedProviderIDDoesNotPanic(t *testing.T) {
	for _, pid := range []string{"aws://broken", "aws:///onlyone", "gce://wrong/a/b", "aws://host/"} {
		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
			Spec:       corev1.NodeSpec{ProviderID: pid},
		}
		ctrlClient := newMemoryCtrlClient(node)
		r := &AWSIPAMReconciler{
			client:  ctrlClient,
			log:     ctrl.Log.WithName("test"),
			options: ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
		}
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "node-1"}}); err == nil {
			t.Fatalf("expected error for malformed providerID %q", pid)
		}
	}
}

func TestAWSIPAMAssignsPodCIDRViaSSA(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///eu-central-1a/i-07577a7bcf3e576f2"},
	}
	ctrlClient := newMemoryCtrlClient(node)
	fakeCore := fakek8s.NewSimpleClientset(node)

	var patchType types.PatchType
	fakeCore.PrependReactor("patch", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patchType = action.(k8stesting.PatchAction).GetPatchType()
		return true, node, nil
	})

	r := &AWSIPAMReconciler{
		client:       ctrlClient,
		log:          ctrl.Log.WithName("test"),
		coreV1Client: fakeCore.CoreV1(),
		ec2Client: &fakeEC2ENI{
			out: &ec2.DescribeNetworkInterfacesOutput{
				NetworkInterfaces: []ec2types.NetworkInterface{
					{
						NetworkInterfaceId: aws.String("eni-1"),
						Ipv6Prefixes:       []ec2types.Ipv6PrefixSpecification{{Ipv6Prefix: aws.String("2001:db8::/80")}},
					},
				},
			},
		},
		options: ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "node-1"}}); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if patchType != types.ApplyPatchType {
		t.Fatalf("expected ApplyPatchType, got %v", patchType)
	}
}

func TestGCEIPAMZeroNetworkInterfacesDoesNotPanic(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "gce-node-1"},
		Spec:       corev1.NodeSpec{ProviderID: "gce://proj/us-west2-a/inst-1"},
	}
	ctrlClient := newMemoryCtrlClient(node)

	r := &GCEIPAMReconciler{
		client: ctrlClient,
		log:    ctrl.Log.WithName("test"),
		getInstance: func(context.Context, string, string, string) (*compute.Instance, error) {
			return &compute.Instance{Name: "inst-1", NetworkInterfaces: nil}, nil
		},
		options: ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gce-node-1"}}); err == nil {
		t.Fatalf("expected error for instance with zero NetworkInterfaces")
	}
}

func TestMetalIPAMHostWatchMappingAndReconcile(t *testing.T) {
	reqs := mapHostToNodeRequest(context.Background(), &kopsapi.Host{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Namespace: "default"},
		Spec:       kopsapi.HostSpec{PodCIDRs: []string{"10.0.1.0/24"}},
	})
	if len(reqs) != 0 {
		t.Fatalf("expected 0 requests for non-kops-system host, got %v", reqs)
	}

	host := &kopsapi.Host{
		ObjectMeta: metav1.ObjectMeta{Name: "metal-1", Namespace: metalHostNamespace},
		Spec:       kopsapi.HostSpec{PodCIDRs: []string{"10.0.1.0/24"}},
	}
	reqs = mapHostToNodeRequest(context.Background(), host)
	if len(reqs) != 1 || reqs[0].Name != "metal-1" {
		t.Fatalf("expected request for metal-1, got %v", reqs)
	}

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "metal-1"}}
	ctrlClient := newMemoryCtrlClient(node, host)
	fakeCore := fakek8s.NewSimpleClientset(node)

	patched := false
	fakeCore.PrependReactor("patch", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, node, nil
	})

	r := &MetalIPAMReconciler{
		client:       ctrlClient,
		log:          ctrl.Log.WithName("test"),
		coreV1Client: fakeCore.CoreV1(),
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "metal-1"}}); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if !patched {
		t.Fatalf("expected MetalIPAM to patch node with Host PodCIDRs")
	}
}
