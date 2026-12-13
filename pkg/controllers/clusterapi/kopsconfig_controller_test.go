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
	"bytes"
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	api "k8s.io/kops/clusterapi/bootstrap/kops/api/v1beta1"
	clusterv1 "k8s.io/kops/clusterapi/snapshot/cluster-api/api/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
)

func newTestKopsConfig(namespace, name, clusterName string) *api.KopsConfig {
	kc := &api.KopsConfig{
		TypeMeta: metav1.TypeMeta{
			APIVersion: api.GroupVersion.String(),
			Kind:       "KopsConfig",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID("kopsconfig-uid-1"),
		},
	}
	if clusterName != "" {
		kc.Labels = map[string]string{
			clusterv1.ClusterNameLabel: clusterName,
		}
	}
	return kc
}

func TestStoreBootstrapData_CreatesSecretWhenAbsent(t *testing.T) {
	kubeClient := newMemoryClient()
	r := &KopsConfigReconciler{client: kubeClient}

	parent := newTestKopsConfig("tenant-a", "worker-1", "my-cluster")
	data := []byte("#!/bin/sh\necho bootstrap\n")

	if err := r.storeBootstrapData(context.Background(), parent, data); err != nil {
		t.Fatalf("storeBootstrapData returned unexpected error: %v", err)
	}

	if kubeClient.createCalls != 1 {
		t.Errorf("expected 1 Create call, got %d", kubeClient.createCalls)
	}
	if kubeClient.updateCalls != 0 {
		t.Errorf("expected 0 Update calls, got %d", kubeClient.updateCalls)
	}

	var got corev1.Secret
	err := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: "worker-1"}, &got)
	if err != nil {
		t.Fatalf("expected bootstrap secret to be created, got error: %v", err)
	}

	if !bytes.Equal(got.Data["value"], data) {
		t.Errorf("secret Data[value] = %q, want %q", got.Data["value"], data)
	}
	if got.Labels[clusterv1.ClusterNameLabel] != "my-cluster" {
		t.Errorf("secret label %q = %q, want %q", clusterv1.ClusterNameLabel, got.Labels[clusterv1.ClusterNameLabel], "my-cluster")
	}
	if got.Type != clusterv1.ClusterSecretType {
		t.Errorf("secret Type = %q, want %q", got.Type, clusterv1.ClusterSecretType)
	}
	if len(got.OwnerReferences) != 1 {
		t.Fatalf("expected 1 OwnerReference, got %d", len(got.OwnerReferences))
	}
	ownerRef := got.OwnerReferences[0]
	if ownerRef.APIVersion != api.GroupVersion.String() || ownerRef.Kind != "KopsConfig" || ownerRef.Name != "worker-1" || ownerRef.UID != parent.UID {
		t.Errorf("unexpected OwnerReference: %+v", ownerRef)
	}
	if ownerRef.Controller == nil || !*ownerRef.Controller {
		t.Errorf("expected OwnerReference.Controller to be true")
	}

	if parent.Status.DataSecretName == nil || *parent.Status.DataSecretName != "worker-1" {
		t.Errorf("expected Status.DataSecretName = %q, got %v", "worker-1", parent.Status.DataSecretName)
	}
	if !parent.Status.Ready {
		t.Errorf("expected Status.Ready = true")
	}
}

func TestStoreBootstrapData_SkipsWriteWhenIdentical(t *testing.T) {
	data := []byte("#!/bin/sh\necho identical\n")

	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-1",
			Namespace: "tenant-a",
			Labels: map[string]string{
				clusterv1.ClusterNameLabel: "my-cluster",
			},
		},
		Data: map[string][]byte{
			"value": append([]byte(nil), data...),
		},
		Type: clusterv1.ClusterSecretType,
	}

	kubeClient := newMemoryClient(existing)
	r := &KopsConfigReconciler{client: kubeClient}
	parent := newTestKopsConfig("tenant-a", "worker-1", "my-cluster")

	if err := r.storeBootstrapData(context.Background(), parent, data); err != nil {
		t.Fatalf("storeBootstrapData returned unexpected error: %v", err)
	}

	if kubeClient.createCalls != 0 {
		t.Errorf("expected 0 Create calls for identical secret, got %d", kubeClient.createCalls)
	}
	if kubeClient.updateCalls != 0 {
		t.Errorf("expected 0 Update calls for identical secret, got %d", kubeClient.updateCalls)
	}
	if parent.Status.DataSecretName == nil || *parent.Status.DataSecretName != "worker-1" {
		t.Errorf("expected Status.DataSecretName = %q, got %v", "worker-1", parent.Status.DataSecretName)
	}
	if !parent.Status.Ready {
		t.Errorf("expected Status.Ready = true")
	}
}

func TestStoreBootstrapData_UpdatesSecretWhenDataDrifts(t *testing.T) {
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-1",
			Namespace: "tenant-a",
			Labels: map[string]string{
				clusterv1.ClusterNameLabel: "my-cluster",
			},
		},
		Data: map[string][]byte{
			"value": []byte("stale-bootstrap-data"),
		},
		Type: clusterv1.ClusterSecretType,
	}

	kubeClient := newMemoryClient(existing)
	r := &KopsConfigReconciler{client: kubeClient}
	parent := newTestKopsConfig("tenant-a", "worker-1", "my-cluster")
	updatedData := []byte("fresh-bootstrap-data")

	if err := r.storeBootstrapData(context.Background(), parent, updatedData); err != nil {
		t.Fatalf("storeBootstrapData returned unexpected error: %v", err)
	}

	if kubeClient.updateCalls != 1 {
		t.Errorf("expected 1 Update call when data drifts, got %d", kubeClient.updateCalls)
	}

	var got corev1.Secret
	if err := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: "worker-1"}, &got); err != nil {
		t.Fatalf("getting updated secret: %v", err)
	}
	if !bytes.Equal(got.Data["value"], updatedData) {
		t.Errorf("updated secret Data[value] = %q, want %q", got.Data["value"], updatedData)
	}
	if got.Labels[clusterv1.ClusterNameLabel] != "my-cluster" {
		t.Errorf("updated secret label %q = %q, want %q", clusterv1.ClusterNameLabel, got.Labels[clusterv1.ClusterNameLabel], "my-cluster")
	}
	if parent.Status.DataSecretName == nil || *parent.Status.DataSecretName != "worker-1" {
		t.Errorf("expected Status.DataSecretName = %q, got %v", "worker-1", parent.Status.DataSecretName)
	}
	if !parent.Status.Ready {
		t.Errorf("expected Status.Ready = true")
	}
}

func TestStoreBootstrapData_UpdatesSecretWhenClusterNameLabelMissing(t *testing.T) {
	data := []byte("matching-data")

	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "worker-1",
			Namespace: "tenant-a",
		},
		Data: map[string][]byte{
			"value": append([]byte(nil), data...),
		},
		Type: clusterv1.ClusterSecretType,
	}

	kubeClient := newMemoryClient(existing)
	r := &KopsConfigReconciler{client: kubeClient}
	parent := newTestKopsConfig("tenant-a", "worker-1", "my-cluster")

	if err := r.storeBootstrapData(context.Background(), parent, data); err != nil {
		t.Fatalf("storeBootstrapData returned unexpected error: %v", err)
	}

	if kubeClient.updateCalls != 1 {
		t.Errorf("expected 1 Update call when ClusterNameLabel is missing, got %d", kubeClient.updateCalls)
	}

	var got corev1.Secret
	if err := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: "worker-1"}, &got); err != nil {
		t.Fatalf("getting updated secret: %v", err)
	}
	if got.Labels[clusterv1.ClusterNameLabel] != "my-cluster" {
		t.Errorf("expected label %q = %q, got %q", clusterv1.ClusterNameLabel, "my-cluster", got.Labels[clusterv1.ClusterNameLabel])
	}
}

func TestStoreBootstrapData_RejectsMissingClusterNameLabel(t *testing.T) {
	kubeClient := newMemoryClient()
	r := &KopsConfigReconciler{client: kubeClient}

	parent := newTestKopsConfig("tenant-a", "worker-1", "")

	err := r.storeBootstrapData(context.Background(), parent, []byte("data"))
	if err == nil {
		t.Fatalf("expected error when ClusterNameLabel is missing, got nil")
	}
	if parent.Status.Ready {
		t.Errorf("expected Status.Ready to remain false on error")
	}
	if parent.Status.DataSecretName != nil {
		t.Errorf("expected Status.DataSecretName to remain nil on error, got %q", *parent.Status.DataSecretName)
	}

	var got corev1.Secret
	getErr := kubeClient.Get(context.Background(), types.NamespacedName{Namespace: "tenant-a", Name: "worker-1"}, &got)
	if !apierrors.IsNotFound(getErr) {
		t.Errorf("expected no secret to be created, got err=%v", getErr)
	}
}

func TestKopsConfigReconciler_NotFound(t *testing.T) {
	kubeClient := newMemoryClient()
	r := &KopsConfigReconciler{client: kubeClient}

	res, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "tenant-a", Name: "missing"},
	})
	if err != nil {
		t.Fatalf("expected nil error for NotFound KopsConfig, got %v", err)
	}
	if res != (ctrl.Result{}) {
		t.Fatalf("expected empty result for NotFound KopsConfig, got %+v", res)
	}
	if !kubeClient.getHadDeadline {
		t.Errorf("expected Reconcile to apply a timeout deadline to ctx")
	}
}
