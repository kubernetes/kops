/*
Copyright 2020 The Kubernetes Authors.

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
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	"k8s.io/kops/cmd/kops-controller/pkg/server"
	"k8s.io/kops/pkg/nodeidentity"
	"k8s.io/kops/pkg/nodelabels"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	defaultRolePruneBudgetPerWindow = 1
	defaultRolePruneWindow          = 5 * time.Minute
	nodeFieldManager                = "kops-controller"
)

// criticalRoleLabels are labels whose accidental mass removal can evict control-plane pods
// or kops-controller itself.
var criticalRoleLabels = map[string]struct{}{
	nodelabels.RoleLabelControlPlane20:        {},
	nodelabels.RoleLabelAPIServer16:           {},
	nodelabels.RoleLabelEtcd:                  {},
	nodelabels.RoleLabelScheduler:             {},
	nodelabels.RoleLabelKubeControllerManager: {},
	nodelabels.RoleLabelKopsController:        {},
}

// NewNodeReconciler is the constructor for a NodeReconciler
func NewNodeReconciler(mgr manager.Manager, identifier nodeidentity.Identifier, opts ...ReconcilerOptions) (*NodeReconciler, error) {
	var opt ReconcilerOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	opt = opt.withDefaults()

	r := &NodeReconciler{
		client:     mgr.GetClient(),
		log:        ctrl.Log.WithName("controllers").WithName("Node"),
		identifier: identifier,
		options:    opt,
		pruneGuard: newRolePruneGuard(defaultRolePruneBudgetPerWindow, defaultRolePruneWindow),
	}

	coreClient, err := corev1client.NewForConfig(mgr.GetConfig())
	if err != nil {
		return nil, fmt.Errorf("error building corev1 client: %w", err)
	}
	r.coreV1Client = coreClient

	return r, nil
}

// NodeReconciler observes Node objects, and labels them with the correct labels for the instancegroup
// This used to be done by the kubelet, but is moving to a central controller for greater security in 1.16
type NodeReconciler struct {
	// client is the controller-runtime client
	client client.Client

	// log is a logr
	log logr.Logger

	// coreV1Client is a client-go client for patching nodes
	coreV1Client corev1client.CoreV1Interface

	// identifier is a provider that can securely map node ProviderIDs to labels
	identifier nodeidentity.Identifier

	options    ReconcilerOptions
	pruneGuard *rolePruneGuard
}

// +kubebuilder:rbac:groups=,resources=nodes,verbs=get;list;watch;patch
// Reconcile is the main reconciler function that observes node changes.
func (r *NodeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	opt := r.options.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, opt.ReconcileTimeout)
	defer cancel()

	log := r.log.WithValues("node", req.Name)

	node := &corev1.Node{}
	if err := r.client.Get(ctx, req.NamespacedName, node); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch node")
		return ctrl.Result{}, err
	}

	if delay, ok := opt.CloudAPIGate.Admit(); !ok {
		metrics.CloudAPIRequestsTotal.WithLabelValues("node", "deferred").Inc()
		log.V(2).Info("deferring node reconcile due to cloud API backpressure", "requeueAfter", delay)
		return ctrl.Result{RequeueAfter: delay}, nil
	}

	start := time.Now()
	info, err := r.identifier.IdentifyNode(ctx, node)
	metrics.CloudAPIDurationSeconds.WithLabelValues("node").Observe(time.Since(start).Seconds())
	if err != nil {
		metrics.CloudAPIRequestsTotal.WithLabelValues("node", "error").Inc()
		return ctrl.Result{}, fmt.Errorf("error identifying node %q: %w", node.Name, err)
	}
	metrics.CloudAPIRequestsTotal.WithLabelValues("node", "ok").Inc()

	labels := info.Labels

	updateLabels := make(map[string]string)
	for k, v := range labels {
		actual, found := node.Labels[k]
		if !found || actual != v {
			updateLabels[k] = v
		}
	}

	// Prune kOps-managed labels the node should no longer have. nodelabels.All is the single
	// list, so adding a role label does not mean remembering to update this one.
	managed := make(map[string]struct{}, len(nodelabels.All()))
	for _, label := range nodelabels.All() {
		managed[label] = struct{}{}
	}

	deleteLabels := make(map[string]struct{})
	for k := range node.Labels {
		if _, isManaged := managed[k]; !isManaged {
			continue
		}
		if _, found := labels[k]; !found {
			deleteLabels[k] = struct{}{}
		}
	}

	// Blast-radius guard (BSRS Ch. 8, Mutiny arXiv:2404.11169): prevent cloud API glitches from
	// stripping critical control-plane or kops-controller role labels across nodes.
	if err := r.checkLabelPruneSafety(node.Name, labels, deleteLabels); err != nil {
		log.Error(err, "blocked unsafe node label prune", "deleteLabels", deleteLabels)
		return ctrl.Result{}, err
	}

	// Stamp a durable bootstrap-completed annotation once the node has reached Ready so a later
	// transient NotReady flap cannot reopen /bootstrap impersonation.
	setBootstrapped := isNodeReady(node) && node.Annotations[server.BootstrappedNodeAnnotation] != "true"

	if len(updateLabels) == 0 && len(deleteLabels) == 0 && !setBootstrapped {
		log.V(4).Info("no label or annotation changes needed")
		return ctrl.Result{}, nil
	}

	if len(updateLabels) > 0 || setBootstrapped {
		if err := applyNodeMetadataSSA(r.coreV1Client, ctx, node.Name, updateLabels, setBootstrapped); err != nil {
			log.Error(err, "failed to apply node metadata via SSA")
			return ctrl.Result{}, err
		}
	}

	if len(deleteLabels) > 0 {
		if err := deleteNodeLabels(r.coreV1Client, ctx, node, deleteLabels); err != nil {
			log.Error(err, "failed to prune node labels")
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{}, nil
}

func (r *NodeReconciler) checkLabelPruneSafety(nodeName string, desiredLabels map[string]string, deleteLabels map[string]struct{}) error {
	if len(deleteLabels) == 0 {
		return nil
	}
	pruningCritical := false
	for k := range deleteLabels {
		if _, isCritical := criticalRoleLabels[k]; isCritical {
			pruningCritical = true
			break
		}
	}
	if !pruningCritical {
		return nil
	}

	if len(desiredLabels) == 0 {
		metrics.LabelPruneBlockedTotal.WithLabelValues("empty_cloud_labels").Inc()
		return fmt.Errorf("refusing to prune critical role labels on node %q when cloud returned empty label set", nodeName)
	}

	if r.pruneGuard != nil && !r.pruneGuard.Allow(nodeName) {
		metrics.LabelPruneBlockedTotal.WithLabelValues("change_budget_exceeded").Inc()
		return fmt.Errorf("refusing to prune critical role labels on node %q: change budget exceeded", nodeName)
	}
	return nil
}

func (r *NodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	opt := r.options.withDefaults()
	return ctrl.NewControllerManagedBy(mgr).
		Named("node").
		For(&corev1.Node{}).
		WithEventFilter(nodeLabelPredicate()).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: opt.MaxConcurrentReconciles,
		}).
		Complete(r)
}

// nodeLabelPredicate filters out routine kubelet status/heartbeat updates so NodeReconciler
// only wakes on Node creation, ProviderID changes, label drift, or initial NodeReady stamping.
func nodeLabelPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(event.CreateEvent) bool {
			return true
		},
		DeleteFunc: func(event.DeleteEvent) bool {
			return false
		},
		GenericFunc: func(event.GenericEvent) bool {
			return false
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldNode, okOld := e.ObjectOld.(*corev1.Node)
			newNode, okNew := e.ObjectNew.(*corev1.Node)
			if !okOld || !okNew {
				return true
			}
			if oldNode.Spec.ProviderID != newNode.Spec.ProviderID {
				return true
			}
			if !maps.Equal(oldNode.Labels, newNode.Labels) {
				return true
			}
			if isNodeReady(newNode) && newNode.Annotations[server.BootstrappedNodeAnnotation] != "true" {
				return true
			}
			return false
		},
	}
}

func isNodeReady(node *corev1.Node) bool {
	if node == nil {
		return false
	}
	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// rolePruneGuard limits how many distinct nodes can have critical role labels pruned within a
// rolling time window, capping the blast radius of stale/corrupt cloud metadata.
type rolePruneGuard struct {
	mu      sync.Mutex
	budget  int
	window  time.Duration
	entries map[string]time.Time
	now     func() time.Time
}

func newRolePruneGuard(budget int, window time.Duration) *rolePruneGuard {
	return &rolePruneGuard{
		budget:  budget,
		window:  window,
		entries: make(map[string]time.Time),
		now:     time.Now,
	}
}

func (g *rolePruneGuard) Allow(nodeName string) bool {
	if g.budget <= 0 {
		return true
	}
	now := g.now()
	cutoff := now.Add(-g.window)

	g.mu.Lock()
	defer g.mu.Unlock()

	for k, ts := range g.entries {
		if ts.Before(cutoff) {
			delete(g.entries, k)
		}
	}
	if _, already := g.entries[nodeName]; already {
		return true
	}
	if len(g.entries) >= g.budget {
		return false
	}
	g.entries[nodeName] = now
	return true
}

type nodeApplyPatch struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   nodeApplyMetadata `json:"metadata"`
	Spec       *nodePatchSpec    `json:"spec,omitempty"`
}

type nodeApplyMetadata struct {
	Name        string            `json:"name"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type nodePatch struct {
	Spec     *nodePatchSpec     `json:"spec,omitempty"`
	Metadata *nodePatchMetadata `json:"metadata,omitempty"`
}

type nodePatchMetadata struct {
	ResourceVersion string             `json:"resourceVersion,omitempty"`
	Labels          map[string]*string `json:"labels,omitempty"`
}

// applyNodeMetadataSSA sets managed labels and/or the durable bootstrapped annotation using
// Server-Side Apply so field ownership is tracked by kube-apiserver.
func applyNodeMetadataSSA(coreClient corev1client.CoreV1Interface, ctx context.Context, nodeName string, setLabels map[string]string, setBootstrapped bool) error {
	meta := nodeApplyMetadata{
		Name: nodeName,
	}
	if len(setLabels) > 0 {
		meta.Labels = setLabels
	}
	if setBootstrapped {
		meta.Annotations = map[string]string{
			server.BootstrappedNodeAnnotation: "true",
		}
	}

	patchObj := &nodeApplyPatch{
		APIVersion: "v1",
		Kind:       "Node",
		Metadata:   meta,
	}
	patchBytes, err := json.Marshal(patchObj)
	if err != nil {
		return fmt.Errorf("building SSA node patch: %w", err)
	}

	klog.V(2).Infof("applying SSA metadata patch for node %q: %s", nodeName, string(patchBytes))

	_, err = coreClient.Nodes().Patch(ctx, nodeName, types.ApplyPatchType, patchBytes, metav1.PatchOptions{
		FieldManager: nodeFieldManager,
		Force:        ptr.To(true),
	})
	if err != nil {
		return fmt.Errorf("applying SSA patch to node %q: %w", nodeName, err)
	}
	return nil
}

// deleteNodeLabels removes deprecated kOps-managed labels with optimistic ResourceVersion concurrency.
func deleteNodeLabels(coreClient corev1client.CoreV1Interface, ctx context.Context, node *corev1.Node, deleteLabels map[string]struct{}) error {
	meta := &nodePatchMetadata{
		ResourceVersion: node.ResourceVersion,
		Labels:          make(map[string]*string, len(deleteLabels)),
	}
	for k := range deleteLabels {
		meta.Labels[k] = nil
	}

	patchBytes, err := json.Marshal(&nodePatch{Metadata: meta})
	if err != nil {
		return fmt.Errorf("building node label delete patch: %w", err)
	}

	klog.V(2).Infof("pruning managed labels on node %q: %s", node.Name, string(patchBytes))

	_, err = coreClient.Nodes().Patch(ctx, node.Name, types.StrategicMergePatchType, patchBytes, metav1.PatchOptions{
		FieldManager: nodeFieldManager,
	})
	if err != nil {
		return fmt.Errorf("pruning labels on node %q: %w", node.Name, err)
	}
	return nil
}
