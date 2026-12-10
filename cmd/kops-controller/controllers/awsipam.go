/*
Copyright 2021 The Kubernetes Authors.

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
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	"k8s.io/kops/util/pkg/awslog"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

type ec2DescribeNetworkInterfacesAPI interface {
	DescribeNetworkInterfaces(ctx context.Context, params *ec2.DescribeNetworkInterfacesInput, optFns ...func(*ec2.Options)) (*ec2.DescribeNetworkInterfacesOutput, error)
}

// NewAWSIPAMReconciler is the constructor for an AWSIPAMReconciler.
func NewAWSIPAMReconciler(ctx context.Context, mgr manager.Manager, opts ...ReconcilerOptions) (*AWSIPAMReconciler, error) {
	klog.Info("Starting aws ipam controller")
	var opt ReconcilerOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	opt = opt.withDefaults()

	r := &AWSIPAMReconciler{
		client:  mgr.GetClient(),
		log:     ctrl.Log.WithName("controllers").WithName("aws-ipam"),
		options: opt,
	}

	coreClient, err := corev1client.NewForConfig(mgr.GetConfig())
	if err != nil {
		return nil, fmt.Errorf("error building corev1 client: %w", err)
	}
	r.coreV1Client = coreClient

	config, err := awsconfig.LoadDefaultConfig(ctx, awslog.WithAWSLogger())
	if err != nil {
		return nil, fmt.Errorf("error loading default AWS config: %w", err)
	}

	metadata := imds.NewFromConfig(config)

	resp, err := metadata.GetRegion(ctx, &imds.GetRegionInput{})
	if err != nil {
		return nil, fmt.Errorf("error querying ec2 metadata service (for region): %w", err)
	}

	ec2Config := config.Copy()
	ec2Config.Region = resp.Region
	r.ec2Client = ec2.NewFromConfig(ec2Config)

	return r, nil
}

// AWSIPAMReconciler observes Node objects and assigns their IPv6 PodCIDRs from the EC2 ENI prefix.
type AWSIPAMReconciler struct {
	client       client.Client
	log          logr.Logger
	coreV1Client corev1client.CoreV1Interface
	ec2Client    ec2DescribeNetworkInterfacesAPI
	options      ReconcilerOptions
}

// +kubebuilder:rbac:groups=,resources=nodes,verbs=get;list;watch;patch
// Reconcile is the main reconciler function that observes node changes.
func (r *AWSIPAMReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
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

	instanceID, err := parseAWSProviderID(node.Spec.ProviderID)
	if err != nil {
		return ctrl.Result{}, err
	}

	if delay, ok := opt.CloudAPIGate.Admit(); !ok {
		metrics.CloudAPIRequestsTotal.WithLabelValues("aws_ipam", "deferred").Inc()
		return ctrl.Result{RequeueAfter: delay}, nil
	}

	start := time.Now()
	eni, err := r.ec2Client.DescribeNetworkInterfaces(ctx, &ec2.DescribeNetworkInterfacesInput{
		Filters: []ec2types.Filter{
			{
				Name:   new("attachment.instance-id"),
				Values: []string{instanceID},
			},
		},
	})
	metrics.CloudAPIDurationSeconds.WithLabelValues("aws_ipam").Observe(time.Since(start).Seconds())
	if err != nil {
		metrics.CloudAPIRequestsTotal.WithLabelValues("aws_ipam", "error").Inc()
		return ctrl.Result{}, err
	}
	metrics.CloudAPIRequestsTotal.WithLabelValues("aws_ipam", "ok").Inc()

	if len(eni.NetworkInterfaces) != 1 {
		return ctrl.Result{}, fmt.Errorf("unexpected number of network interfaces for instance %q: %v", instanceID, len(eni.NetworkInterfaces))
	}

	if len(eni.NetworkInterfaces[0].Ipv6Prefixes) != 1 {
		return ctrl.Result{}, fmt.Errorf("unexpected amount of ipv6 prefixes on interface %q: %v", aws.ToString(eni.NetworkInterfaces[0].NetworkInterfaceId), len(eni.NetworkInterfaces[0].Ipv6Prefixes))
	}

	ipv6Address := aws.ToString(eni.NetworkInterfaces[0].Ipv6Prefixes[0].Ipv6Prefix)
	if ipv6Address == "" {
		return ctrl.Result{}, fmt.Errorf("empty ipv6 prefix on interface %q", aws.ToString(eni.NetworkInterfaces[0].NetworkInterfaceId))
	}
	podCIDRs := []string{ipv6Address}
	if err := patchNodePodCIDRs(r.coreV1Client, ctx, node, podCIDRs); err != nil {
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

func (r *AWSIPAMReconciler) SetupWithManager(mgr ctrl.Manager) error {
	opt := r.options.withDefaults()
	return ctrl.NewControllerManagedBy(mgr).
		Named("aws_ipam").
		For(&corev1.Node{}).
		WithEventFilter(cloudIPAMNodePredicate()).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: opt.MaxConcurrentReconciles,
		}).
		Complete(r)
}

func cloudIPAMNodePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			node, ok := e.Object.(*corev1.Node)
			return ok && len(node.Spec.PodCIDRs) == 0 && node.Spec.ProviderID != ""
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
				return false
			}
			if len(newNode.Spec.PodCIDRs) != 0 || newNode.Spec.ProviderID == "" {
				return false
			}
			return oldNode.Spec.ProviderID != newNode.Spec.ProviderID || len(oldNode.Spec.PodCIDRs) != 0
		},
	}
}

type nodePatchSpec struct {
	PodCIDR  string   `json:"podCIDR,omitempty"`
	PodCIDRs []string `json:"podCIDRs,omitempty"`
}

// patchNodePodCIDRs assigns podCIDRs on the Node using Server-Side Apply.
func patchNodePodCIDRs(coreClient corev1client.CoreV1Interface, ctx context.Context, node *corev1.Node, podCIDRs []string) error {
	klog.Infof("assigning podCIDRs %v to node %q", podCIDRs, node.ObjectMeta.Name)
	spec := &nodePatchSpec{
		PodCIDRs: podCIDRs,
	}
	if len(podCIDRs) > 0 {
		spec.PodCIDR = podCIDRs[0]
	}
	patchObj := &nodeApplyPatch{
		APIVersion: "v1",
		Kind:       "Node",
		Metadata: nodeApplyMetadata{
			Name: node.Name,
		},
		Spec: spec,
	}
	nodePatchJson, err := json.Marshal(patchObj)
	if err != nil {
		return fmt.Errorf("building node patch: %w", err)
	}

	klog.V(2).Infof("sending SSA podCIDRs patch for node %q: %s", node.Name, string(nodePatchJson))

	_, err = coreClient.Nodes().Patch(ctx, node.Name, types.ApplyPatchType, nodePatchJson, metav1.PatchOptions{
		FieldManager: nodeFieldManager,
		Force:        ptr.To(true),
	})
	if err != nil {
		return fmt.Errorf("applying patch to node: %w", err)
	}

	return nil
}
