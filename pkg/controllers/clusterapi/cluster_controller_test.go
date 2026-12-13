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

package clusterapi

import (
	"context"
	"fmt"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	api "k8s.io/kops/clusterapi/bootstrap/kops/api/v1beta1"
	capikops "k8s.io/kops/clusterapi/controlplane/kops/api/v1beta1"
	kopsapi "k8s.io/kops/pkg/apis/kops/v1alpha2"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type storeKey struct {
	group     string
	kind      string
	namespace string
	name      string
}

type recordedPatch struct {
	gvk         schema.GroupVersionKind
	namespace   string
	name        string
	subresource bool
	obj         *unstructured.Unstructured
}

// memoryClient is a minimal thread-safe in-memory controller-runtime client for unit tests.
type memoryClient struct {
	client.Client

	mu             sync.Mutex
	objects        map[storeKey]client.Object
	patches        []recordedPatch
	createCalls    int
	updateCalls    int
	getHadDeadline bool
}

func newMemoryClient(objs ...client.Object) *memoryClient {
	c := &memoryClient{
		objects: make(map[storeKey]client.Object),
	}
	for _, obj := range objs {
		c.putLocked(obj)
	}
	return c
}

func keyForObject(obj client.Object, key types.NamespacedName) (storeKey, error) {
	switch o := obj.(type) {
	case *kopsapi.Cluster:
		return storeKey{group: kopsapi.GroupName, kind: "Cluster", namespace: key.Namespace, name: key.Name}, nil
	case *corev1.Secret:
		return storeKey{group: "", kind: "Secret", namespace: key.Namespace, name: key.Name}, nil
	case *api.KopsConfig:
		return storeKey{group: api.GroupVersion.Group, kind: "KopsConfig", namespace: key.Namespace, name: key.Name}, nil
	case *unstructured.Unstructured:
		gvk := o.GroupVersionKind()
		return storeKey{group: gvk.Group, kind: gvk.Kind, namespace: key.Namespace, name: key.Name}, nil
	default:
		return storeKey{}, fmt.Errorf("unsupported test object type %T", obj)
	}
}

func cloneTypedObject(obj client.Object) client.Object {
	switch o := obj.(type) {
	case *kopsapi.Cluster:
		return o.DeepCopy()
	case *corev1.Secret:
		return o.DeepCopy()
	case *api.KopsConfig:
		return o.DeepCopy()
	default:
		return obj
	}
}

func (c *memoryClient) putLocked(obj client.Object) {
	k, err := keyForObject(obj, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()})
	if err != nil {
		panic(err)
	}
	c.objects[k] = cloneTypedObject(obj)
}

func (c *memoryClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := ctx.Deadline(); ok {
		c.getHadDeadline = true
	}

	k, err := keyForObject(obj, key)
	if err != nil {
		return err
	}
	stored, ok := c.objects[k]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Group: k.group, Resource: k.kind}, key.Name)
	}

	switch dst := obj.(type) {
	case *kopsapi.Cluster:
		*dst = *stored.(*kopsapi.Cluster).DeepCopy()
	case *corev1.Secret:
		*dst = *stored.(*corev1.Secret).DeepCopy()
	case *api.KopsConfig:
		*dst = *stored.(*api.KopsConfig).DeepCopy()
	case *unstructured.Unstructured:
		dst.Object = stored.(*unstructured.Unstructured).Object
	default:
		return fmt.Errorf("unsupported Get destination type %T", obj)
	}
	return nil
}

func (c *memoryClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.createCalls++
	k, err := keyForObject(obj, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()})
	if err != nil {
		return err
	}
	if _, exists := c.objects[k]; exists {
		return apierrors.NewAlreadyExists(schema.GroupResource{Group: k.group, Resource: k.kind}, k.name)
	}
	c.objects[k] = cloneTypedObject(obj)
	return nil
}

func (c *memoryClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.updateCalls++
	k, err := keyForObject(obj, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()})
	if err != nil {
		return err
	}
	if _, exists := c.objects[k]; !exists {
		return apierrors.NewNotFound(schema.GroupResource{Group: k.group, Resource: k.kind}, k.name)
	}
	c.objects[k] = cloneTypedObject(obj)
	return nil
}

func (c *memoryClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return fmt.Errorf("memoryClient.Patch expects *unstructured.Unstructured, got %T", obj)
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.patches = append(c.patches, recordedPatch{
		gvk:       u.GroupVersionKind(),
		namespace: u.GetNamespace(),
		name:      u.GetName(),
		obj:       u,
	})
	c.putLocked(u)
	return nil
}

func (c *memoryClient) Status() client.SubResourceWriter {
	return &memoryStatusWriter{parent: c}
}

type memoryStatusWriter struct {
	client.SubResourceWriter
	parent *memoryClient
}

func (w *memoryStatusWriter) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return fmt.Errorf("memoryStatusWriter.Patch expects *unstructured.Unstructured, got %T", obj)
	}
	w.parent.mu.Lock()
	defer w.parent.mu.Unlock()

	w.parent.patches = append(w.parent.patches, recordedPatch{
		gvk:         u.GroupVersionKind(),
		namespace:   u.GetNamespace(),
		name:        u.GetName(),
		subresource: true,
		obj:         u,
	})
	return nil
}

func TestClusterReconciler_WritesOnlyInClusterNamespace(t *testing.T) {
	cluster := &kopsapi.Cluster{
		TypeMeta: metav1.TypeMeta{
			APIVersion: kopsapi.SchemeGroupVersion.String(),
			Kind:       "Cluster",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test.example.com",
			Namespace: "tenant-a",
			UID:       types.UID("cluster-uid-1"),
		},
		Spec: kopsapi.ClusterSpec{
			Project: "my-gcp-project",
			Subnets: []kopsapi.ClusterSubnetSpec{
				{Name: "us-central1-a", Region: "us-central1"},
			},
		},
	}

	kubeClient := newMemoryClient(cluster)

	var findEndpointsHadDeadline bool
	r := &ClusterReconciler{
		client: kubeClient,
		findEndpoints: func(ctx context.Context, c *kopsapi.Cluster) ([]capikops.SystemEndpoint, error) {
			_, findEndpointsHadDeadline = ctx.Deadline()
			return []capikops.SystemEndpoint{
				{
					Type:     capikops.SystemEndpointTypeKubeAPIServer,
					Endpoint: "api.test.example.com",
					Scope:    capikops.SystemEndpointScopeExternal,
				},
				{
					Type:     capikops.SystemEndpointTypeKopsController,
					Endpoint: "api.internal.test.example.com",
					Scope:    capikops.SystemEndpointScopeInternal,
				},
			}, nil
		},
	}

	res, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{
			Namespace: "tenant-a",
			Name:      "test.example.com",
		},
	})
	if err != nil {
		t.Fatalf("Reconcile returned unexpected error: %v", err)
	}
	if res != (ctrl.Result{}) {
		t.Fatalf("expected empty result, got %+v", res)
	}
	if !findEndpointsHadDeadline {
		t.Errorf("expected Reconcile to apply a timeout deadline to ctx")
	}

	safeName := gce.SafeClusterName(cluster.Name)
	var foundGCPCluster, foundSecret, foundKCP, foundKCPStatus, foundCAPICluster bool
	for _, p := range kubeClient.patches {
		if p.namespace == "kube-system" {
			t.Errorf("cross-namespace write detected: patched %s %s/%s in kube-system", p.gvk.Kind, p.namespace, p.name)
		}
		if p.namespace != "tenant-a" {
			t.Errorf("expected namespace %q for %s %q, got %q", "tenant-a", p.gvk.Kind, p.name, p.namespace)
		}
		switch {
		case p.gvk.Kind == "GCPCluster" && !p.subresource:
			foundGCPCluster = true
			if p.name != safeName {
				t.Errorf("expected GCPCluster name %q, got %q", safeName, p.name)
			}
		case p.gvk.Kind == "Secret" && !p.subresource:
			foundSecret = true
			if p.name != safeName+"-kubeconfig" {
				t.Errorf("expected Secret name %q, got %q", safeName+"-kubeconfig", p.name)
			}
		case p.gvk.Kind == "KopsControlPlane" && !p.subresource:
			foundKCP = true
		case p.gvk.Kind == "KopsControlPlane" && p.subresource:
			foundKCPStatus = true
		case p.gvk.Kind == "Cluster" && p.gvk.Group == "cluster.x-k8s.io" && !p.subresource:
			foundCAPICluster = true
		}
	}

	if !foundGCPCluster {
		t.Errorf("expected GCPCluster to be applied in tenant-a")
	}
	if !foundSecret {
		t.Errorf("expected kubeconfig Secret to be applied in tenant-a")
	}
	if !foundKCP || !foundKCPStatus {
		t.Errorf("expected KopsControlPlane and its status to be applied in tenant-a (obj=%v, status=%v)", foundKCP, foundKCPStatus)
	}
	if !foundCAPICluster {
		t.Errorf("expected CAPI Cluster to be applied in tenant-a")
	}

	// Verify GCPCluster exists in tenant-a and not in kube-system.
	gcpGVK := schema.GroupVersionKind{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1beta1",
		Kind:    "GCPCluster",
	}
	tenantGCP := &unstructured.Unstructured{}
	tenantGCP.SetGroupVersionKind(gcpGVK)
	if err := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: safeName}, tenantGCP); err != nil {
		t.Fatalf("expected GCPCluster in tenant-a, got error: %v", err)
	}
	kubeSystemGCP := &unstructured.Unstructured{}
	kubeSystemGCP.SetGroupVersionKind(gcpGVK)
	if err := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "kube-system", Name: safeName}, kubeSystemGCP); !apierrors.IsNotFound(err) {
		t.Errorf("expected NotFound for GCPCluster in kube-system, got err=%v", err)
	}
}

func TestClusterReconciler_RejectsEmptyNamespace(t *testing.T) {
	cluster := &kopsapi.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "no-ns.example.com",
			Namespace: "",
		},
		Spec: kopsapi.ClusterSpec{
			Project: "my-gcp-project",
			Subnets: []kopsapi.ClusterSubnetSpec{
				{Name: "us-central1-a", Region: "us-central1"},
			},
		},
	}

	kubeClient := newMemoryClient(cluster)

	r := &ClusterReconciler{
		client: kubeClient,
		findEndpoints: func(ctx context.Context, c *kopsapi.Cluster) ([]capikops.SystemEndpoint, error) {
			t.Errorf("findEndpoints should not be called when cluster namespace is empty")
			return nil, nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{
			Namespace: "",
			Name:      "no-ns.example.com",
		},
	})
	if err == nil {
		t.Fatalf("expected error for cluster with empty namespace, got nil")
	}
	if len(kubeClient.patches) != 0 {
		t.Errorf("expected no patches when cluster namespace is empty, got %d", len(kubeClient.patches))
	}
}

func TestClusterReconciler_NotFound(t *testing.T) {
	kubeClient := newMemoryClient()
	r := &ClusterReconciler{client: kubeClient}

	res, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{
			Namespace: "tenant-a",
			Name:      "does-not-exist",
		},
	})
	if err != nil {
		t.Fatalf("expected nil error for NotFound cluster, got %v", err)
	}
	if res != (ctrl.Result{}) {
		t.Fatalf("expected empty result for NotFound cluster, got %+v", res)
	}
	if !kubeClient.getHadDeadline {
		t.Errorf("expected Reconcile to set a context deadline")
	}
}
