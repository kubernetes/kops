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

package capimanager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func newUnstructuredMachine(namespace, name, clusterName, providerID, deploymentName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "cluster.x-k8s.io/v1beta1",
			"kind":       "Machine",
			"metadata": map[string]any{
				"namespace": namespace,
				"name":      name,
				"labels": map[string]any{
					"cluster.x-k8s.io/deployment-name": deploymentName,
				},
			},
			"spec": map[string]any{
				"clusterName": clusterName,
				"providerID":  providerID,
			},
		},
	}
}

type indexKey struct {
	gvk   schema.GroupVersionKind
	field string
}

// fakeMachineClient implements client.Client (List) and client.FieldIndexer for Machine tests
// without requiring unvendored controller-runtime/pkg/client/fake.
type fakeMachineClient struct {
	client.Client
	objects        []*unstructured.Unstructured
	indexes        map[indexKey]client.IndexerFunc
	missingIdxErr  func(field string) error
	indexedCalls   int
	unindexedCalls int
	listErr        error
}

func newFakeMachineClient(objs ...*unstructured.Unstructured) *fakeMachineClient {
	return &fakeMachineClient{
		objects: objs,
		indexes: make(map[indexKey]client.IndexerFunc),
		missingIdxErr: func(field string) error {
			return fmt.Errorf("index with name %s does not exist", field)
		},
	}
}

func (f *fakeMachineClient) IndexField(_ context.Context, obj client.Object, field string, extractValue client.IndexerFunc) error {
	gvk := obj.GetObjectKind().GroupVersionKind()
	f.indexes[indexKey{gvk: gvk, field: field}] = extractValue
	return nil
}

func (f *fakeMachineClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.listErr != nil {
		return f.listErr
	}

	uList, ok := list.(*unstructured.UnstructuredList)
	if !ok {
		return fmt.Errorf("unexpected list type %T", list)
	}

	var listOpts client.ListOptions
	for _, opt := range opts {
		opt.ApplyToList(&listOpts)
	}

	gvk := uList.GroupVersionKind()
	var reqs []struct {
		field string
		value string
		fn    client.IndexerFunc
	}
	if listOpts.FieldSelector != nil && !listOpts.FieldSelector.Empty() {
		f.indexedCalls++
		for _, req := range listOpts.FieldSelector.Requirements() {
			fn, exists := f.indexes[indexKey{gvk: gvk, field: req.Field}]
			if !exists {
				return f.missingIdxErr(req.Field)
			}
			reqs = append(reqs, struct {
				field string
				value string
				fn    client.IndexerFunc
			}{field: req.Field, value: req.Value, fn: fn})
		}
	} else {
		f.unindexedCalls++
	}

	uList.Items = nil
	for _, obj := range f.objects {
		if obj.GroupVersionKind() != gvk {
			continue
		}
		if listOpts.Namespace != "" && obj.GetNamespace() != listOpts.Namespace {
			continue
		}
		matched := true
		for _, req := range reqs {
			vals := req.fn(obj)
			if !slices.Contains(vals, req.value) {
				matched = false
				break
			}
		}
		if matched {
			uList.Items = append(uList.Items, *obj.DeepCopy())
		}
	}
	return nil
}

func TestFindMachineByProviderIDIndexed(t *testing.T) {
	ctx := context.Background()
	m1 := newUnstructuredMachine("kube-system", "m-1", "cluster-a", "gce://proj/us-central1-a/node-1", "nodes-a")
	m2 := newUnstructuredMachine("kube-system", "m-2", "cluster-a", "gce://proj/us-central1-a/node-2", "nodes-b")

	fc := newFakeMachineClient(m1, m2)
	if err := SetupFieldIndexer(ctx, fc); err != nil {
		t.Fatalf("SetupFieldIndexer() error = %v", err)
	}
	mgr := NewManager(fc)

	got, err := mgr.FindMachineByProviderID(ctx, "gce://proj/us-central1-a/node-2", types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-a",
	})
	if err != nil {
		t.Fatalf("FindMachineByProviderID() error = %v", err)
	}
	if got == nil {
		t.Fatal("FindMachineByProviderID() = nil, want machine m-2")
	}
	if got.GetDeploymentName() != "nodes-b" {
		t.Fatalf("GetDeploymentName() = %q, want %q", got.GetDeploymentName(), "nodes-b")
	}
	if fc.indexedCalls != 1 || fc.unindexedCalls != 0 {
		t.Fatalf("calls indexed=%d unindexed=%d, want 1 and 0", fc.indexedCalls, fc.unindexedCalls)
	}

	missing, err := mgr.FindMachineByProviderID(ctx, "gce://proj/us-central1-a/does-not-exist", types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-a",
	})
	if err != nil {
		t.Fatalf("FindMachineByProviderID(missing) error = %v", err)
	}
	if missing != nil {
		t.Fatalf("FindMachineByProviderID(missing) = %v, want nil", missing)
	}
}

func TestFindMachineByProviderIDFallbackUnindexed(t *testing.T) {
	ctx := context.Background()
	m1 := newUnstructuredMachine("kube-system", "m-1", "cluster-a", "gce://proj/us-central1-a/node-1", "nodes-a")

	errorVariants := []struct {
		name string
		err  func(field string) error
	}{
		{
			name: "cache missing index",
			err:  func(field string) error { return fmt.Errorf("index with name %s does not exist", field) },
		},
		{
			name: "fake client missing index",
			err:  func(field string) error { return fmt.Errorf("no index with name %s has been registered", field) },
		},
		{
			name: "apiserver unsupported field selector",
			err:  func(field string) error { return fmt.Errorf("field label not supported: %s", field) },
		},
	}

	for _, tc := range errorVariants {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeMachineClient(m1)
			fc.missingIdxErr = tc.err
			mgr := NewManager(fc)

			got, err := mgr.FindMachineByProviderID(ctx, "gce://proj/us-central1-a/node-1", types.NamespacedName{
				Namespace: "kube-system",
				Name:      "cluster-a",
			})
			if err != nil {
				t.Fatalf("FindMachineByProviderID() error = %v", err)
			}
			if got == nil {
				t.Fatal("FindMachineByProviderID() = nil, want machine m-1")
			}
			if got.GetDeploymentName() != "nodes-a" {
				t.Fatalf("GetDeploymentName() = %q, want %q", got.GetDeploymentName(), "nodes-a")
			}
			if fc.indexedCalls != 1 || fc.unindexedCalls != 1 {
				t.Fatalf("calls indexed=%d unindexed=%d, want 1 and 1", fc.indexedCalls, fc.unindexedCalls)
			}
		})
	}
}

func TestFindMachineByProviderIDNonIndexErrorDoesNotFallback(t *testing.T) {
	ctx := context.Background()
	fc := newFakeMachineClient()
	fc.listErr = errors.New("apiserver unavailable")
	mgr := NewManager(fc)

	_, err := mgr.FindMachineByProviderID(ctx, "gce://proj/us-central1-a/node-1", types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-a",
	})
	if err == nil {
		t.Fatal("FindMachineByProviderID() error = nil, want error")
	}
	if fc.unindexedCalls != 0 {
		t.Fatalf("unindexed fallback calls = %d, want 0", fc.unindexedCalls)
	}
}

func TestFindMachineByProviderIDMultiClusterFiltering(t *testing.T) {
	ctx := context.Background()
	const sharedProviderID = "gce://proj/us-central1-a/node-1"

	mClusterA := newUnstructuredMachine("kube-system", "m-a", "cluster-a", sharedProviderID, "deploy-a")
	mClusterB := newUnstructuredMachine("kube-system", "m-b", "cluster-b", sharedProviderID, "deploy-b")

	fc := newFakeMachineClient(mClusterA, mClusterB)
	if err := SetupFieldIndexer(ctx, fc); err != nil {
		t.Fatalf("SetupFieldIndexer() error = %v", err)
	}
	mgr := NewManager(fc)

	gotB, err := mgr.FindMachineByProviderID(ctx, sharedProviderID, types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-b",
	})
	if err != nil {
		t.Fatalf("FindMachineByProviderID(cluster-b) error = %v", err)
	}
	if gotB == nil || gotB.GetDeploymentName() != "deploy-b" {
		t.Fatalf("FindMachineByProviderID(cluster-b) = %v, want deploy-b", gotB)
	}

	gotC, err := mgr.FindMachineByProviderID(ctx, sharedProviderID, types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-c",
	})
	if err != nil {
		t.Fatalf("FindMachineByProviderID(cluster-c) error = %v", err)
	}
	if gotC != nil {
		t.Fatalf("FindMachineByProviderID(cluster-c) = %v, want nil", gotC)
	}
}

func TestFindMachineByProviderIDDuplicateError(t *testing.T) {
	ctx := context.Background()
	const dupProviderID = "gce://proj/us-central1-a/node-dup"

	m1 := newUnstructuredMachine("kube-system", "m-1", "cluster-a", dupProviderID, "deploy-1")
	m2 := newUnstructuredMachine("kube-system", "m-2", "cluster-a", dupProviderID, "deploy-2")

	fc := newFakeMachineClient(m1, m2)
	if err := SetupFieldIndexer(ctx, fc); err != nil {
		t.Fatalf("SetupFieldIndexer() error = %v", err)
	}
	mgr := NewManager(fc)

	_, err := mgr.FindMachineByProviderID(ctx, dupProviderID, types.NamespacedName{
		Namespace: "kube-system",
		Name:      "cluster-a",
	})
	if err == nil {
		t.Fatal("FindMachineByProviderID() error = nil, want duplicate providerID error")
	}
	if !strings.Contains(err.Error(), "multiple machines") {
		t.Fatalf("unexpected error: %v", err)
	}
}
