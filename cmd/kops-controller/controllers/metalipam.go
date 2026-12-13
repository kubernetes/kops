/*
Copyright 2024 The Kubernetes Authors.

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
	"fmt"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"
	kopsapi "k8s.io/kops/pkg/apis/kops/v1alpha2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const metalHostNamespace = "kops-system"

// NewMetalIPAMReconciler is the constructor for a MetalIPAMReconciler.
func NewMetalIPAMReconciler(ctx context.Context, mgr manager.Manager, opts ...ReconcilerOptions) (*MetalIPAMReconciler, error) {
	klog.Info("starting metal ipam controller")
	var opt ReconcilerOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	opt = opt.withDefaults()

	r := &MetalIPAMReconciler{
		client:  mgr.GetClient(),
		log:     ctrl.Log.WithName("controllers").WithName("metal_ipam"),
		options: opt,
	}

	coreClient, err := corev1client.NewForConfig(mgr.GetConfig())
	if err != nil {
		return nil, fmt.Errorf("building corev1 client: %w", err)
	}
	r.coreV1Client = coreClient

	return r, nil
}

// MetalIPAMReconciler observes Node and Host objects, assigning Node.Spec.PodCIDRs from the matching Host record.
type MetalIPAMReconciler struct {
	client       client.Client
	log          logr.Logger
	coreV1Client corev1client.CoreV1Interface
	options      ReconcilerOptions
}

// +kubebuilder:rbac:groups=,resources=nodes,verbs=get;list;watch;patch
// Reconcile is the main reconciler function that observes node changes.
func (r *MetalIPAMReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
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

	if len(node.Spec.PodCIDRs) != 0 {
		log.V(2).Info("node already has pod cidrs, skipping")
		return ctrl.Result{}, nil
	}

	host := &kopsapi.Host{}
	id := types.NamespacedName{
		Namespace: metalHostNamespace,
		Name:      node.Name,
	}
	if err := r.client.Get(ctx, id, host); err != nil {
		if apierrors.IsNotFound(err) {
			log.Info("host record not yet present, waiting for Host watch event", "id", id)
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch host", "id", id)
		return ctrl.Result{}, err
	}

	if len(host.Spec.PodCIDRs) == 0 {
		log.Info("host record has no pod cidrs, waiting for Host update")
		return ctrl.Result{}, nil
	}

	log.Info("assigning pod cidrs to node", "pod.cidrs", host.Spec.PodCIDRs)
	if err := patchNodePodCIDRs(r.coreV1Client, ctx, node, host.Spec.PodCIDRs); err != nil {
		log.Error(err, "unable to patch node")
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

func (r *MetalIPAMReconciler) SetupWithManager(mgr ctrl.Manager) error {
	opt := r.options.withDefaults()
	return ctrl.NewControllerManagedBy(mgr).
		Named("metal_ipam").
		For(&corev1.Node{}).
		WithEventFilter(metalIPAMNodePredicate()).
		Watches(&kopsapi.Host{}, handler.EnqueueRequestsFromMapFunc(mapHostToNodeRequest)).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: opt.MaxConcurrentReconciles,
		}).
		Complete(r)
}

func mapHostToNodeRequest(_ context.Context, obj client.Object) []reconcile.Request {
	host, ok := obj.(*kopsapi.Host)
	if !ok || host.Namespace != metalHostNamespace || len(host.Spec.PodCIDRs) == 0 {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: host.Name}}}
}

func metalIPAMNodePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			switch o := e.Object.(type) {
			case *corev1.Node:
				return len(o.Spec.PodCIDRs) == 0
			case *kopsapi.Host:
				return o.Namespace == metalHostNamespace && len(o.Spec.PodCIDRs) > 0
			default:
				return false
			}
		},
		DeleteFunc: func(event.DeleteEvent) bool {
			return false
		},
		GenericFunc: func(event.GenericEvent) bool {
			return false
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			switch newObj := e.ObjectNew.(type) {
			case *corev1.Node:
				oldNode, ok := e.ObjectOld.(*corev1.Node)
				return ok && len(newObj.Spec.PodCIDRs) == 0 && len(oldNode.Spec.PodCIDRs) != 0
			case *kopsapi.Host:
				return newObj.Namespace == metalHostNamespace && len(newObj.Spec.PodCIDRs) > 0
			default:
				return false
			}
		},
	}
}
