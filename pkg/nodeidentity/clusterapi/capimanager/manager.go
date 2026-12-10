/*
Copyright 2025 The Kubernetes Authors.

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

// Package capimanager looks up Cluster API objects via the controller-runtime
// client; it is separate from the clusterapi types package so that nodeup
// (which links the types via pkg/bootstrap) does not link controller-runtime.
package capimanager

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/kops/pkg/nodeidentity/clusterapi"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// MachineProviderIDIndex is the field index key for Cluster API Machine spec.providerID.
const MachineProviderIDIndex = "spec.providerID"

var machineGVK = schema.GroupVersionKind{
	Group:   "cluster.x-k8s.io",
	Kind:    "Machine",
	Version: "v1beta1",
}

type Manager struct {
	kubeClient client.Client
}

func NewManager(kubeClient client.Client) *Manager {
	return &Manager{
		kubeClient: kubeClient,
	}
}

// SetupFieldIndexer registers a field index on Cluster API v1beta1 Machine objects for spec.providerID.
func SetupFieldIndexer(ctx context.Context, indexer client.FieldIndexer) error {
	machine := &unstructured.Unstructured{}
	machine.SetGroupVersionKind(machineGVK)
	return indexer.IndexField(ctx, machine, MachineProviderIDIndex, func(obj client.Object) []string {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok {
			return nil
		}
		providerID, _, _ := unstructured.NestedString(u.Object, "spec", "providerID")
		if providerID == "" {
			return nil
		}
		return []string{providerID}
	})
}

func isMissingIndexError(err error) bool {
	if apierrors.IsBadRequest(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "no index with name") ||
		(strings.Contains(msg, "index with name") && strings.Contains(msg, "does not exist")) ||
		strings.Contains(msg, "field label not supported")
}

// FindMachineByProviderID returns the Machine with the given spec.providerID, or nil if not found.
// Machines belonging to CAPI clusters other than capiCluster are ignored; note that
// capiCluster.Name is the Machine's spec.clusterName (for CAPG, the kOps cluster name escaped with
// gce.SafeClusterName), not the kOps cluster name.
func (m *Manager) FindMachineByProviderID(ctx context.Context, providerID string, capiCluster types.NamespacedName) (*clusterapi.Machine, error) {
	var machines unstructured.UnstructuredList
	machines.SetGroupVersionKind(machineGVK)
	err := m.kubeClient.List(ctx, &machines,
		client.InNamespace(capiCluster.Namespace),
		client.MatchingFields{MachineProviderIDIndex: providerID},
	)
	if err != nil {
		if ctx.Err() != nil || !isMissingIndexError(err) {
			return nil, fmt.Errorf("error listing machines: %w", err)
		}
		// Fall back to a namespace-scoped scan when the client does not have the field index registered.
		machines = unstructured.UnstructuredList{}
		machines.SetGroupVersionKind(machineGVK)
		if err := m.kubeClient.List(ctx, &machines, client.InNamespace(capiCluster.Namespace)); err != nil {
			return nil, fmt.Errorf("error listing machines: %w", err)
		}
	}
	var matches []*unstructured.Unstructured
	for i := range machines.Items {
		machine := &machines.Items[i]
		machineSpecProviderID, _, _ := unstructured.NestedString(machine.Object, "spec", "providerID")
		if machineSpecProviderID != providerID {
			continue
		}
		machineClusterName, _, _ := unstructured.NestedString(machine.Object, "spec", "clusterName")
		if machineClusterName != capiCluster.Name {
			continue
		}
		matches = append(matches, machine)
	}
	if len(matches) > 0 {
		if len(matches) > 1 {
			return nil, fmt.Errorf("found multiple machines with providerID %q", providerID)
		}
		machine := matches[0]
		machine = machine.DeepCopy()
		return clusterapi.NewMachine(machine), nil
	}

	return nil, nil
}
