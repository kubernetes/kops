/*
Copyright 2023 The Kubernetes Authors.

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
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/api/compute/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

type gceInstanceGetter func(ctx context.Context, project, zone, instanceID string) (*compute.Instance, error)

// NewGCEIPAMReconciler is the constructor for a GCEIPAMReconciler.
func NewGCEIPAMReconciler(ctx context.Context, mgr manager.Manager, opts ...ReconcilerOptions) (*GCEIPAMReconciler, error) {
	klog.Info("starting gce ipam controller")
	var opt ReconcilerOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	opt = opt.withDefaults()

	r := &GCEIPAMReconciler{
		client:  mgr.GetClient(),
		log:     ctrl.Log.WithName("controllers").WithName("gce-ipam"),
		options: opt,
	}

	coreClient, err := corev1client.NewForConfig(mgr.GetConfig())
	if err != nil {
		return nil, fmt.Errorf("building corev1 client: %w", err)
	}
	r.coreV1Client = coreClient

	gceClient, err := compute.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("building compute API client: %w", err)
	}
	r.gceClient = gceClient
	r.getInstance = func(callCtx context.Context, project, zone, instanceID string) (*compute.Instance, error) {
		return r.gceClient.Instances.Get(project, zone, instanceID).Context(callCtx).Do()
	}

	return r, nil
}

// GCEIPAMReconciler observes Node objects, assigning their `PodCIDRs` from the instance's `ExternalIpv6`.
type GCEIPAMReconciler struct {
	client       client.Client
	log          logr.Logger
	coreV1Client corev1client.CoreV1Interface
	gceClient    *compute.Service
	getInstance  gceInstanceGetter
	options      ReconcilerOptions
}

// +kubebuilder:rbac:groups=,resources=nodes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch

// Reconcile is the main reconciler function that observes node changes.
func (r *GCEIPAMReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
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
		return ctrl.Result{}, nil
	}

	// CCM Node Controller has not populated ProviderID yet.
	if node.Spec.ProviderID == "" {
		log.V(2).Info("node has empty provider ID")
		return ctrl.Result{}, nil
	}

	project, zone, instanceID, err := parseGCEProviderID(node.Spec.ProviderID)
	if err != nil {
		return ctrl.Result{}, err
	}

	if delay, ok := opt.CloudAPIGate.Admit(); !ok {
		metrics.CloudAPIRequestsTotal.WithLabelValues("gce_ipam", "deferred").Inc()
		return ctrl.Result{RequeueAfter: delay}, nil
	}

	start := time.Now()
	instance, err := r.getInstance(ctx, project, zone, instanceID)
	metrics.CloudAPIDurationSeconds.WithLabelValues("gce_ipam").Observe(time.Since(start).Seconds())
	if err != nil {
		metrics.CloudAPIRequestsTotal.WithLabelValues("gce_ipam", "error").Inc()
		return ctrl.Result{}, fmt.Errorf("getting instance %s/%s/%s: %w", project, zone, instanceID, err)
	}
	metrics.CloudAPIRequestsTotal.WithLabelValues("gce_ipam", "ok").Inc()

	if instance == nil || len(instance.NetworkInterfaces) == 0 {
		return ctrl.Result{}, fmt.Errorf("instance %s/%s/%s has no network interfaces", project, zone, instanceID)
	}

	var ipv6Addresses []string
	for _, nic := range instance.NetworkInterfaces {
		for _, ipv6AccessConfig := range nic.Ipv6AccessConfigs {
			if ipv6AccessConfig.ExternalIpv6 != "" {
				ipv6Address := fmt.Sprintf("%s/%d", ipv6AccessConfig.ExternalIpv6, ipv6AccessConfig.ExternalIpv6PrefixLength)
				ipv6Addresses = append(ipv6Addresses, ipv6Address)
			}
		}
	}

	if len(ipv6Addresses) == 0 {
		return ctrl.Result{}, fmt.Errorf("no ipv6 address found on instance %s/%s/%s (interface %q)", project, zone, instanceID, instance.NetworkInterfaces[0].Name)
	}
	if len(ipv6Addresses) != 1 {
		return ctrl.Result{}, fmt.Errorf("multiple ipv6 addresses found on instance %s/%s/%s: %v", project, zone, instanceID, ipv6Addresses)
	}

	podCIDRs := []string{ipv6Addresses[0]}
	if err := patchNodePodCIDRs(r.coreV1Client, ctx, node, podCIDRs); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

func (r *GCEIPAMReconciler) SetupWithManager(mgr ctrl.Manager) error {
	opt := r.options.withDefaults()
	return ctrl.NewControllerManagedBy(mgr).
		Named("gce_ipam").
		For(&corev1.Node{}).
		WithEventFilter(cloudIPAMNodePredicate()).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: opt.MaxConcurrentReconciles,
		}).
		Complete(r)
}
