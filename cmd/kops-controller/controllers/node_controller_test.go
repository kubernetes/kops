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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakek8s "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/kops/cmd/kops-controller/pkg/server"
	kopsapi "k8s.io/kops/pkg/apis/kops/v1alpha2"
	"k8s.io/kops/pkg/nodeidentity"
	"k8s.io/kops/pkg/nodelabels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

type memoryCtrlClient struct {
	client.Client
	nodes map[string]*corev1.Node
	hosts map[types.NamespacedName]*kopsapi.Host
}

func newMemoryCtrlClient(objs ...client.Object) *memoryCtrlClient {
	m := &memoryCtrlClient{
		nodes: make(map[string]*corev1.Node),
		hosts: make(map[types.NamespacedName]*kopsapi.Host),
	}
	for _, obj := range objs {
		switch o := obj.(type) {
		case *corev1.Node:
			m.nodes[o.Name] = o.DeepCopy()
		case *kopsapi.Host:
			m.hosts[types.NamespacedName{Namespace: o.Namespace, Name: o.Name}] = o.DeepCopy()
		}
	}
	return m
}

func (m *memoryCtrlClient) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	switch dst := obj.(type) {
	case *corev1.Node:
		n, ok := m.nodes[key.Name]
		if !ok {
			return apierrors.NewNotFound(schema.GroupResource{Resource: "nodes"}, key.Name)
		}
		n.DeepCopyInto(dst)
		return nil
	case *kopsapi.Host:
		h, ok := m.hosts[key]
		if !ok {
			return apierrors.NewNotFound(schema.GroupResource{Group: "kops.k8s.io", Resource: "hosts"}, key.Name)
		}
		h.DeepCopyInto(dst)
		return nil
	default:
		return apierrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
}

type stubNodeIdentifier struct {
	fn func(ctx context.Context, node *corev1.Node) (*nodeidentity.Info, error)
}

func (s *stubNodeIdentifier) IdentifyNode(ctx context.Context, node *corev1.Node) (*nodeidentity.Info, error) {
	return s.fn(ctx, node)
}

func TestNodeLabelPredicateFiltersHeartbeats(t *testing.T) {
	pred := nodeLabelPredicate()

	base := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "node-1",
			Labels:      map[string]string{"kops.k8s.io/instancegroup": "nodes"},
			Annotations: map[string]string{server.BootstrappedNodeAnnotation: "true"},
		},
		Spec: corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-123"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}

	heartbeat := base.DeepCopy()
	heartbeat.Status.Conditions[0].LastHeartbeatTime = metav1.Now()
	if pred.Update(event.UpdateEvent{ObjectOld: base, ObjectNew: heartbeat}) {
		t.Fatalf("expected heartbeat-only update to be filtered out")
	}

	noProvider := base.DeepCopy()
	noProvider.Spec.ProviderID = ""
	if !pred.Update(event.UpdateEvent{ObjectOld: noProvider, ObjectNew: base}) {
		t.Fatalf("expected ProviderID update to trigger reconcile")
	}

	unbootstrapped := base.DeepCopy()
	delete(unbootstrapped.Annotations, server.BootstrappedNodeAnnotation)
	if !pred.Update(event.UpdateEvent{ObjectOld: unbootstrapped, ObjectNew: unbootstrapped}) {
		t.Fatalf("expected Ready node without bootstrapped annotation to trigger reconcile")
	}

	if pred.Delete(event.DeleteEvent{Object: base}) {
		t.Fatalf("expected delete event to be filtered out")
	}
}

func TestNodeReconcilerSSAAndBootstrappedAnnotation(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-1"},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-abc"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}

	ctrlClient := newMemoryCtrlClient(node)
	fakeCore := fakek8s.NewSimpleClientset(node)

	var seenPatchTypes []types.PatchType
	fakeCore.PrependReactor("patch", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		seenPatchTypes = append(seenPatchTypes, pa.GetPatchType())
		return true, node, nil
	})

	r := &NodeReconciler{
		client:       ctrlClient,
		log:          ctrl.Log.WithName("test"),
		coreV1Client: fakeCore.CoreV1(),
		identifier: &stubNodeIdentifier{
			fn: func(context.Context, *corev1.Node) (*nodeidentity.Info, error) {
				return &nodeidentity.Info{
					Labels: map[string]string{nodelabels.RoleLabelNode16: ""},
				}, nil
			},
		},
		options:    ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
		pruneGuard: newRolePruneGuard(1, 5*time.Minute),
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "worker-1"}}); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if len(seenPatchTypes) != 1 || seenPatchTypes[0] != types.ApplyPatchType {
		t.Fatalf("expected single Server-Side Apply patch, got %v", seenPatchTypes)
	}
}

func TestNodeReconcilerMutinyAndKiviGuards(t *testing.T) {
	nodes := []*corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "cp-1", Labels: map[string]string{nodelabels.RoleLabelControlPlane20: "", nodelabels.RoleLabelKopsController: ""}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cp-2", Labels: map[string]string{nodelabels.RoleLabelControlPlane20: "", nodelabels.RoleLabelKopsController: ""}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cp-3", Labels: map[string]string{nodelabels.RoleLabelControlPlane20: "", nodelabels.RoleLabelKopsController: ""}}},
	}
	ctrlClient := newMemoryCtrlClient(nodes[0], nodes[1], nodes[2])
	fakeCore := fakek8s.NewSimpleClientset(nodes[0], nodes[1], nodes[2])
	fakeCore.PrependReactor("patch", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nodes[0], nil
	})

	rEmpty := &NodeReconciler{
		client:       ctrlClient,
		log:          ctrl.Log.WithName("test"),
		coreV1Client: fakeCore.CoreV1(),
		identifier: &stubNodeIdentifier{
			fn: func(context.Context, *corev1.Node) (*nodeidentity.Info, error) {
				return &nodeidentity.Info{Labels: map[string]string{}}, nil
			},
		},
		options:    ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
		pruneGuard: newRolePruneGuard(1, 5*time.Minute),
	}
	if _, err := rEmpty.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "cp-1"}}); err == nil {
		t.Fatalf("expected empty-label Mutiny guard to block stripping control-plane labels")
	}

	rBudget := &NodeReconciler{
		client:       ctrlClient,
		log:          ctrl.Log.WithName("test"),
		coreV1Client: fakeCore.CoreV1(),
		identifier: &stubNodeIdentifier{
			fn: func(context.Context, *corev1.Node) (*nodeidentity.Info, error) {
				return &nodeidentity.Info{Labels: map[string]string{nodelabels.RoleLabelNode16: ""}}, nil
			},
		},
		options:    ReconcilerOptions{CloudAPIGate: NewCloudAPIGate(100, 100)},
		pruneGuard: newRolePruneGuard(1, 5*time.Minute),
	}

	if _, err := rBudget.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "cp-1"}}); err != nil {
		t.Fatalf("first node within budget should succeed, got: %v", err)
	}
	if _, err := rBudget.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "cp-2"}}); err == nil {
		t.Fatalf("second control-plane node prune should be blocked by change budget")
	}
	if _, err := rBudget.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "cp-3"}}); err == nil {
		t.Fatalf("third control-plane node prune should be blocked by change budget")
	}
}

func TestNodeReconcilerBackpressureDefersWithoutCallingCloud(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}
	ctrlClient := newMemoryCtrlClient(node)

	gate := NewCloudAPIGate(0.01, 1)
	if _, ok := gate.Admit(); !ok {
		t.Fatalf("expected initial token")
	}

	called := false
	r := &NodeReconciler{
		client: ctrlClient,
		log:    ctrl.Log.WithName("test"),
		identifier: &stubNodeIdentifier{
			fn: func(context.Context, *corev1.Node) (*nodeidentity.Info, error) {
				called = true
				return &nodeidentity.Info{}, nil
			},
		},
		options: ReconcilerOptions{CloudAPIGate: gate},
	}

	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "worker-1"}})
	if err != nil {
		t.Fatalf("expected nil error on backpressure deferral, got %v", err)
	}
	if res.RequeueAfter <= 0 {
		t.Fatalf("expected positive RequeueAfter on backpressure deferral, got %v", res.RequeueAfter)
	}
	if called {
		t.Fatalf("cloud identifier must not be invoked when gate denies admission")
	}
}
