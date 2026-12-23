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

package gce

import (
	"context"
	"fmt"
	"regexp"
	"sync"

	compute "google.golang.org/api/compute/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	karpenterNodeClaimGVK = schema.GroupVersionKind{
		Group:   "karpenter.sh",
		Version: "v1",
		Kind:    "NodeClaim",
	}
	karpenterNodeClaimListGVK = schema.GroupVersionKind{
		Group:   "karpenter.sh",
		Version: "v1",
		Kind:    "NodeClaimList",
	}
	gceNodeClassGVK = schema.GroupVersionKind{
		Group:   "karpenter.kops.k8s.io",
		Version: "v1alpha1",
		Kind:    "GCENodeClass",
	}
	// Matches global or regional GCE instance template URLs or partial paths.
	instanceTemplatePattern = regexp.MustCompile(`^(?:.*?/)??(?:projects/([^/]+)/)?(?:global|regions/([^/]+))/instanceTemplates/([^/]+)$`)
)

// KarpenterVerifier resolves the authoritative GCE InstanceTemplate for direct (non-MIG)
// instances managed by Karpenter via GCENodeClass.
//
// It keeps a small providerID -> NodeClaim name index to avoid listing every NodeClaim on every
// bootstrap request, while always issuing a real-time GET on the matched NodeClaim so deletion and
// ownership state are never stale. GCE InstanceTemplates are immutable, so fetched templates are
// cached by reference.
type KarpenterVerifier struct {
	kubeReader     client.Reader
	computeService *compute.Service
	project        string
	clusterName    string

	indexMu      sync.RWMutex
	refreshMu    sync.Mutex
	claimByPID   map[string]string
	templatesMu  sync.RWMutex
	templates    map[string]*compute.InstanceTemplate
}

// NewKarpenterVerifier constructs a KarpenterVerifier. It returns nil if kubeReader is nil.
func NewKarpenterVerifier(kubeReader client.Reader, computeService *compute.Service, project, clusterName string) *KarpenterVerifier {
	if kubeReader == nil {
		return nil
	}
	return &KarpenterVerifier{
		kubeReader:     kubeReader,
		computeService: computeService,
		project:        project,
		clusterName:    clusterName,
		claimByPID:     make(map[string]string),
		templates:      make(map[string]*compute.InstanceTemplate),
	}
}

// GetInstanceTemplateForNode verifies that instance belongs to this cluster and matches an
// existing Karpenter NodeClaim referencing a GCENodeClass, and returns that GCENodeClass's GCE
// InstanceTemplate.
//
// When requireActive is true (during bootstrap authentication), a NodeClaim with a non-zero
// deletionTimestamp is rejected so terminating instances cannot re-bootstrap.
func (v *KarpenterVerifier) GetInstanceTemplateForNode(ctx context.Context, instance *compute.Instance, requireActive bool) (*compute.InstanceTemplate, error) {
	if v == nil || v.kubeReader == nil {
		return nil, fmt.Errorf("cannot find owner for instance %s", instance.Name)
	}

	wantClusterLabel := SafeClusterName(v.clusterName)
	if got := instance.Labels[gceLabelNameKubernetesCluster]; got != wantClusterLabel {
		return nil, fmt.Errorf("instance %s cluster label %q does not match expected %q", instance.Name, got, wantClusterLabel)
	}

	zone := LastComponent(instance.Zone)
	providerID := fmt.Sprintf("gce://%s/%s/%s", v.project, zone, instance.Name)

	claim, err := v.getNodeClaim(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if requireActive && claim.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("Karpenter NodeClaim %q for instance %s is being deleted", claim.GetName(), instance.Name)
	}

	nodeClassGroup, _, _ := unstructured.NestedString(claim.Object, "spec", "nodeClassRef", "group")
	nodeClassKind, _, _ := unstructured.NestedString(claim.Object, "spec", "nodeClassRef", "kind")
	nodeClassName, _, _ := unstructured.NestedString(claim.Object, "spec", "nodeClassRef", "name")
	if nodeClassGroup != gceNodeClassGVK.Group || nodeClassKind != gceNodeClassGVK.Kind || nodeClassName == "" {
		return nil, fmt.Errorf("NodeClaim %q nodeClassRef %s/%s %q is not a GCENodeClass", claim.GetName(), nodeClassGroup, nodeClassKind, nodeClassName)
	}

	nodeClass := &unstructured.Unstructured{}
	nodeClass.SetGroupVersionKind(gceNodeClassGVK)
	if err := v.kubeReader.Get(ctx, types.NamespacedName{Name: nodeClassName}, nodeClass); err != nil {
		return nil, fmt.Errorf("getting GCENodeClass %q for NodeClaim %q: %w", nodeClassName, claim.GetName(), err)
	}

	templateRef, _, _ := unstructured.NestedString(nodeClass.Object, "spec", "instanceTemplate")
	return v.getInstanceTemplate(ctx, nodeClassName, templateRef)
}

func (v *KarpenterVerifier) getNodeClaim(ctx context.Context, providerID string) (*unstructured.Unstructured, error) {
	if name, ok := v.lookupClaimName(providerID); ok {
		claim, err := v.fetchNodeClaim(ctx, name, providerID)
		if err == nil {
			return claim, nil
		}
		// The cached claim may have been deleted and replaced; fall through to refresh.
	}

	name, err := v.refreshAndLookup(ctx, providerID)
	if err != nil {
		return nil, err
	}
	return v.fetchNodeClaim(ctx, name, providerID)
}

func (v *KarpenterVerifier) lookupClaimName(providerID string) (string, bool) {
	v.indexMu.RLock()
	name, ok := v.claimByPID[providerID]
	v.indexMu.RUnlock()
	return name, ok
}

func (v *KarpenterVerifier) fetchNodeClaim(ctx context.Context, name, providerID string) (*unstructured.Unstructured, error) {
	claim := &unstructured.Unstructured{}
	claim.SetGroupVersionKind(karpenterNodeClaimGVK)
	if err := v.kubeReader.Get(ctx, types.NamespacedName{Name: name}, claim); err != nil {
		return nil, fmt.Errorf("getting Karpenter NodeClaim %q: %w", name, err)
	}
	gotPID, _, _ := unstructured.NestedString(claim.Object, "status", "providerID")
	if gotPID != providerID {
		return nil, fmt.Errorf("Karpenter NodeClaim %q providerID %q does not match %q", name, gotPID, providerID)
	}
	return claim, nil
}

func (v *KarpenterVerifier) refreshAndLookup(ctx context.Context, providerID string) (string, error) {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	// Another concurrent miss may have refreshed the index while we waited.
	if name, ok := v.lookupClaimName(providerID); ok {
		if _, err := v.fetchNodeClaim(ctx, name, providerID); err == nil {
			return name, nil
		}
	}

	claims := &unstructured.UnstructuredList{}
	claims.SetGroupVersionKind(karpenterNodeClaimListGVK)
	if err := v.kubeReader.List(ctx, claims); err != nil {
		return "", fmt.Errorf("listing Karpenter NodeClaims: %w", err)
	}

	next := make(map[string]string, len(claims.Items))
	for i := range claims.Items {
		claim := &claims.Items[i]
		pid, _, _ := unstructured.NestedString(claim.Object, "status", "providerID")
		if pid != "" {
			next[pid] = claim.GetName()
		}
	}

	v.indexMu.Lock()
	v.claimByPID = next
	name, ok := v.claimByPID[providerID]
	v.indexMu.Unlock()

	if !ok {
		return "", fmt.Errorf("no Karpenter NodeClaim found with providerID %q", providerID)
	}
	return name, nil
}

func (v *KarpenterVerifier) getInstanceTemplate(ctx context.Context, nodeClassName, templateRef string) (*compute.InstanceTemplate, error) {
	match := instanceTemplatePattern.FindStringSubmatch(templateRef)
	if match == nil {
		return nil, fmt.Errorf("GCENodeClass %q instanceTemplate %q is not a valid GCE instance template reference", nodeClassName, templateRef)
	}
	tplProject, tplRegion, tplName := match[1], match[2], match[3]
	if tplProject != "" && tplProject != v.project {
		return nil, fmt.Errorf("GCENodeClass %q instanceTemplate project %q does not match cluster project %q", nodeClassName, tplProject, v.project)
	}

	cacheKey := tplRegion + "/" + tplName
	v.templatesMu.RLock()
	cached, ok := v.templates[cacheKey]
	v.templatesMu.RUnlock()
	if ok {
		return cached, nil
	}

	var tpl *compute.InstanceTemplate
	var err error
	if tplRegion == "" {
		tpl, err = v.computeService.InstanceTemplates.Get(v.project, tplName).Context(ctx).Do()
	} else {
		tpl, err = v.computeService.RegionInstanceTemplates.Get(v.project, tplRegion, tplName).Context(ctx).Do()
	}
	if err != nil {
		return nil, fmt.Errorf("error fetching GCE instance template %q: %w", tplName, err)
	}

	v.templatesMu.Lock()
	v.templates[cacheKey] = tpl
	v.templatesMu.Unlock()
	return tpl, nil
}
