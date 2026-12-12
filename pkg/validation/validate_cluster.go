/*
Copyright 2019 The Kubernetes Authors.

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

package validation

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/pager"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/dns"
	"k8s.io/kops/upup/pkg/fi"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/cloudinstances"
)

// ValidationCluster uses a cluster to validate.
type ValidationCluster struct {
	Failures []*ValidationError `json:"failures,omitempty"`

	Nodes []*ValidationNode `json:"nodes,omitempty"`
}

// ValidationError holds a validation failure
type ValidationError struct {
	Kind    string `json:"type,omitempty"`
	Name    string `json:"name,omitempty"`
	Message string `json:"message,omitempty"`
	// The InstanceGroup field is used to indicate which instance group this validation error is coming from
	InstanceGroup *kops.InstanceGroup `json:"instanceGroup,omitempty"`
}

type ClusterValidator interface {
	// Validate validates a k8s cluster
	Validate(ctx context.Context) (*ValidationCluster, error)
}

type clusterValidatorImpl struct {
	cluster    *kops.Cluster
	cloud      fi.Cloud
	restConfig *rest.Config
	k8sClient  kubernetes.Interface

	// allInstanceGroups is the list of all instance groups in the cluster
	allInstanceGroups []*kops.InstanceGroup

	// filterInstanceGroups is a function that returns true if the instance group should be validated
	filterInstanceGroups func(ig *kops.InstanceGroup) bool

	// filterPodsForValidation is a function that returns true if the pod should be validated
	filterPodsForValidation func(pod *v1.Pod) bool

	// podsOnValidatedNodesOnly restricts pod validation to the pods scheduled
	// on the nodes of the instance groups being validated.
	podsOnValidatedNodesOnly bool

	maxUnreadyNodes int
}

func (v *ValidationCluster) addError(failure *ValidationError) {
	v.Failures = append(v.Failures, failure)
}

// ValidationNode represents the validation status for a node
type ValidationNode struct {
	Name     string             `json:"name,omitempty"`
	Zone     string             `json:"zone,omitempty"`
	Role     string             `json:"role,omitempty"`
	Hostname string             `json:"hostname,omitempty"`
	Status   v1.ConditionStatus `json:"status,omitempty"`
}

// hasPlaceHolderIP checks if the API DNS has been updated.
func hasPlaceHolderIP(host string) (string, error) {
	apiAddr, err := url.Parse(host)
	if err != nil {
		return "", fmt.Errorf("unable to parse Kubernetes cluster API URL: %v", err)
	}
	hostAddrs, err := net.LookupHost(apiAddr.Hostname())
	if err != nil {
		return "", fmt.Errorf("unable to resolve Kubernetes cluster API URL dns: %v", err)
	}

	sort.Strings(hostAddrs)
	for _, h := range hostAddrs {
		if h == dns.PlaceholderIP || h == dns.PlaceholderIPv6 {
			return h, nil
		}
	}

	return "", nil
}

func NewClusterValidator(cluster *kops.Cluster, cloud fi.Cloud, instanceGroupList *kops.InstanceGroupList, filterInstanceGroups func(ig *kops.InstanceGroup) bool, filterPodsForValidation func(pod *v1.Pod) bool, maxUnreadyNodes int, restConfig *rest.Config, k8sClient kubernetes.Interface) (ClusterValidator, error) {
	var allInstanceGroups []*kops.InstanceGroup

	for i := range instanceGroupList.Items {
		ig := &instanceGroupList.Items[i]
		allInstanceGroups = append(allInstanceGroups, ig)
	}

	if len(allInstanceGroups) == 0 {
		return nil, fmt.Errorf("no InstanceGroup objects found")
	}

	// If no filter is provided, validate all instance groups
	if filterInstanceGroups == nil {
		filterInstanceGroups = func(ig *kops.InstanceGroup) bool {
			return true
		}
	}

	// If no filter is provided, validate all pods
	if filterPodsForValidation == nil {
		filterPodsForValidation = func(pod *v1.Pod) bool {
			return true
		}
	}

	return &clusterValidatorImpl{
		cluster:                 cluster,
		cloud:                   cloud,
		allInstanceGroups:       allInstanceGroups,
		restConfig:              restConfig,
		k8sClient:               k8sClient,
		filterInstanceGroups:    filterInstanceGroups,
		filterPodsForValidation: filterPodsForValidation,
		maxUnreadyNodes:         maxUnreadyNodes,
	}, nil
}

// NewInstanceGroupValidator returns a validator that only considers the given
// instance groups: their cloud groups, the nodes backing them, and the critical
// pods scheduled on those nodes.
//
// The rest of the cluster is ignored. In a very large cluster there is often a
// node or a pod somewhere that is not ready, so validating the whole cluster
// cannot be relied on to wait for a single instance group to come up.
func NewInstanceGroupValidator(cluster *kops.Cluster, cloud fi.Cloud, instanceGroups []*kops.InstanceGroup, maxUnreadyNodes int, restConfig *rest.Config, k8sClient kubernetes.Interface) (ClusterValidator, error) {
	if len(instanceGroups) == 0 {
		return nil, fmt.Errorf("no InstanceGroup objects to validate")
	}

	return &clusterValidatorImpl{
		cluster: cluster,
		cloud:   cloud,
		// Only these instance groups are passed to the cloud provider, which
		// then skips the cloud groups (and their instances) of all the others.
		allInstanceGroups:        instanceGroups,
		restConfig:               restConfig,
		k8sClient:                k8sClient,
		filterInstanceGroups:     func(ig *kops.InstanceGroup) bool { return true },
		filterPodsForValidation:  func(pod *v1.Pod) bool { return true },
		podsOnValidatedNodesOnly: true,
		maxUnreadyNodes:          maxUnreadyNodes,
	}, nil
}

func (v *clusterValidatorImpl) Validate(ctx context.Context) (*ValidationCluster, error) {
	validation := &ValidationCluster{}

	if v.cluster.PublishesDNSRecords() {
		dnsProvider := kops.ExternalDNSProviderDNSController
		if v.cluster.Spec.ExternalDNS != nil && v.cluster.Spec.ExternalDNS.Provider == kops.ExternalDNSProviderExternalDNS {
			dnsProvider = kops.ExternalDNSProviderExternalDNS
		}

		hasPlaceHolderIPAddress, err := hasPlaceHolderIP(v.restConfig.Host)
		if err != nil {
			return nil, err
		}

		if hasPlaceHolderIPAddress != "" {
			message := fmt.Sprintf("Validation Failed\n\n"+
				"The %[1]v Kubernetes deployment has not updated the Kubernetes cluster's API DNS entry to the correct IP address."+
				"  The API DNS IP address is the placeholder address that kops creates: %[2]v."+
				"  Please wait about 5-10 minutes for a control plane node to start, %[1]v to launch, and DNS to propagate."+
				"  The %[1]v deployment logs may contain more diagnostic information."+
				"  Etcd and the API DNS entries must be updated for a kops Kubernetes cluster to start.", dnsProvider, hasPlaceHolderIPAddress)
			validation.addError(&ValidationError{
				Kind:    "dns",
				Name:    "apiserver",
				Message: message,
			})
			return validation, nil
		}
	}

	warnUnmatched := false

	nodeList, err := v.k8sClient.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		// The API server is commonly unreachable because the control plane
		// instances never launched. Node-level validation is impossible, but the
		// cloud provider can still say why the instance groups are short, so
		// report that instead of only an opaque dial error.
		validation.addError(&ValidationError{
			Kind:    "apiserver",
			Name:    v.cluster.Name,
			Message: fmt.Sprintf("error listing nodes: %v", err),
		})

		cloudGroups, groupsErr := v.cloud.GetCloudGroups(v.cluster, v.allInstanceGroups, warnUnmatched, nil)
		if groupsErr != nil {
			return nil, fmt.Errorf("error listing nodes: %w (and error listing cloud groups: %w)", err, groupsErr)
		}
		failureReporter, _ := v.cloud.(cloudinstances.GroupFailureReporter)
		for _, cloudGroup := range cloudGroups {
			if cloudGroup.InstanceGroup == nil || !v.filterInstanceGroups(cloudGroup.InstanceGroup) {
				continue
			}
			validation.validateGroupSize(ctx, cloudGroup, failureReporter)
		}
		return validation, nil
	}

	cloudGroups, err := v.cloud.GetCloudGroups(v.cluster, v.allInstanceGroups, warnUnmatched, nodeList.Items)
	if err != nil {
		return nil, err
	}

	var toleratedNodes map[string]bool
	if v.maxUnreadyNodes > 0 {
		var notReadyWorkerNodes []string
		for _, cloudGroup := range cloudGroups {
			if cloudGroup.InstanceGroup != nil && cloudGroup.InstanceGroup.Spec.Role.HasNode() {
				var allMembers []*cloudinstances.CloudInstance
				allMembers = append(allMembers, cloudGroup.Ready...)
				allMembers = append(allMembers, cloudGroup.NeedUpdate...)

				for _, member := range allMembers {
					if member.Status == cloudinstances.CloudInstanceStatusDetached {
						continue
					}
					if member.State == cloudinstances.WarmPool {
						continue
					}

					if member.Node == nil || !isNodeReady(member.Node) {
						if member.Node != nil {
							notReadyWorkerNodes = append(notReadyWorkerNodes, member.Node.Name)
						} else {
							notReadyWorkerNodes = append(notReadyWorkerNodes, member.ID)
						}
					}
				}
			}
		}

		if len(notReadyWorkerNodes) > 0 && len(notReadyWorkerNodes) <= v.maxUnreadyNodes {
			toleratedNodes = make(map[string]bool)
			for _, n := range notReadyWorkerNodes {
				toleratedNodes[n] = true
			}
			sort.Strings(notReadyWorkerNodes)
			klog.Warningf("Tolerating %d non-ready worker node(s): %s", len(notReadyWorkerNodes), strings.Join(notReadyWorkerNodes, ", "))
		}
	}

	failureReporter, _ := v.cloud.(cloudinstances.GroupFailureReporter)

	readyNodes, nodeInstanceGroupMapping := validation.validateNodes(ctx, cloudGroups, v.allInstanceGroups, v.filterInstanceGroups, toleratedNodes, failureReporter)

	filterPodsForValidation := v.filterPodsForValidation
	if v.podsOnValidatedNodesOnly {
		// A pod that is not bound to a node yet cannot be attributed to an
		// instance group, so it is ignored as well.
		baseFilter := filterPodsForValidation
		filterPodsForValidation = func(pod *v1.Pod) bool {
			if _, found := nodeInstanceGroupMapping[pod.Spec.NodeName]; !found {
				return false
			}
			return baseFilter(pod)
		}
	}

	if err := validation.collectPodFailures(ctx, v.k8sClient, readyNodes, nodeInstanceGroupMapping, filterPodsForValidation, toleratedNodes); err != nil {
		return nil, fmt.Errorf("cannot get pod health for %q: %v", v.cluster.Name, err)
	}

	return validation, nil
}

var masterStaticPods = []string{
	"kube-apiserver",
	"kube-controller-manager",
	"kube-scheduler",
}

func (v *ValidationCluster) collectPodFailures(ctx context.Context, client kubernetes.Interface, readyNodes []v1.Node, nodeInstanceGroupMapping map[string]*kops.InstanceGroup, podValidationFilter func(pod *v1.Pod) bool, toleratedNodes map[string]bool) error {
	log := klog.FromContext(ctx)

	masterWithoutPod := map[string]map[string]bool{}

	for _, node := range readyNodes {
		labels := node.GetLabels()
		if _, found := labels["node-role.kubernetes.io/control-plane"]; found {
			masterWithoutPod[node.Name] = map[string]bool{}
			for _, pod := range masterStaticPods {
				masterWithoutPod[node.Name][pod] = true
			}
		}
	}

	err := pager.New(pager.SimplePageFunc(func(opts metav1.ListOptions) (runtime.Object, error) {
		return client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, opts)
	})).EachListItem(context.TODO(), metav1.ListOptions{}, func(obj runtime.Object) error {
		pod := obj.(*v1.Pod)

		app := pod.GetLabels()["k8s-app"]
		if pod.Namespace == "kube-system" && masterWithoutPod[pod.Spec.NodeName][app] {
			delete(masterWithoutPod[pod.Spec.NodeName], app)
		}

		// Ignore pods that we don't want to validate
		if !podValidationFilter(pod) {
			return nil
		}

		priority := pod.Spec.PriorityClassName
		if priority != "system-cluster-critical" && priority != "system-node-critical" {
			return nil
		}

		if pod.Status.Phase == v1.PodSucceeded {
			return nil
		}

		var podNode *kops.InstanceGroup
		if priority == "system-node-critical" {
			podNode = nodeInstanceGroupMapping[pod.Spec.NodeName]
		}

		if toleratedNodes[pod.Spec.NodeName] {
			return nil
		}

		if pod.Status.Phase == v1.PodPending {
			v.addError(&ValidationError{
				Kind:          "Pod",
				Name:          pod.Namespace + "/" + pod.Name,
				Message:       fmt.Sprintf("%s pod %q is pending", priority, pod.Name),
				InstanceGroup: podNode,
			})
			return nil
		}
		if pod.Status.Phase == v1.PodUnknown {
			v.addError(&ValidationError{
				Kind:          "Pod",
				Name:          pod.Namespace + "/" + pod.Name,
				Message:       fmt.Sprintf("%s pod %q is unknown phase", priority, pod.Name),
				InstanceGroup: podNode,
			})
			return nil
		}
		var notready []string
		for _, container := range pod.Status.ContainerStatuses {
			if !container.Ready {
				notready = append(notready, container.Name)
				log.V(2).Info("container not ready", "pod", pod.Name, "container", container.Name, "state", container.State)
			}
		}
		if len(notready) != 0 {
			v.addError(&ValidationError{
				Kind:          "Pod",
				Name:          pod.Namespace + "/" + pod.Name,
				Message:       fmt.Sprintf("%s pod %q is not ready (%s)", priority, pod.Name, strings.Join(notready, ",")),
				InstanceGroup: podNode,
			})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("error listing Pods: %v", err)
	}

	for node, nodeMap := range masterWithoutPod {
		for app := range nodeMap {
			v.addError(&ValidationError{
				Kind:          "Node",
				Name:          node,
				Message:       fmt.Sprintf("control-plane node %q is missing %s pod", node, app),
				InstanceGroup: nodeInstanceGroupMapping[node],
			})
		}
	}

	return nil
}

// reportGroupFailures queries the cloud provider for provisioning errors on
// a group that's short on instances and appends them as validation failures.
// failureReporter may be nil if the cloud does not support this capability.
func (v *ValidationCluster) reportGroupFailures(ctx context.Context, failureReporter cloudinstances.GroupFailureReporter, cloudGroup *cloudinstances.CloudInstanceGroup) {
	if failureReporter == nil || cloudGroup.InstanceGroup == nil {
		return
	}
	failures, err := failureReporter.GetGroupFailures(ctx, cloudGroup)
	if err != nil {
		klog.Warningf("error getting cloud provider errors for InstanceGroup %q: %v", cloudGroup.InstanceGroup.Name, err)
		return
	}
	for _, e := range failures {
		message := fmt.Sprintf("cloud provider error %s: %s", e.Code, e.Message)
		if e.Instance != "" {
			message = fmt.Sprintf("cloud provider error %s for instance %s: %s", e.Code, e.Instance, e.Message)
		}
		switch {
		case e.Count > 1 && !e.LastSeen.IsZero():
			message = fmt.Sprintf("%s (observed %d times, most recent %s)", message, e.Count, e.LastSeen.Format(time.RFC3339))
		case e.Count > 1:
			message = fmt.Sprintf("%s (observed %d times)", message, e.Count)
		}
		v.addError(&ValidationError{
			Kind:          "InstanceGroup",
			Name:          cloudGroup.InstanceGroup.Name,
			Message:       message,
			InstanceGroup: cloudGroup.InstanceGroup,
		})
	}
}

// validateGroupSize reports a group that has fewer instances than its target
// size, along with any provisioning errors the cloud provider attributes to it.
func (v *ValidationCluster) validateGroupSize(ctx context.Context, cloudGroup *cloudinstances.CloudInstanceGroup, failureReporter cloudinstances.GroupFailureReporter) {
	numNodes := 0
	for _, m := range slices.Concat(cloudGroup.Ready, cloudGroup.NeedUpdate) {
		if m.Status != cloudinstances.CloudInstanceStatusDetached {
			numNodes++
		}
	}
	if numNodes >= cloudGroup.TargetSize {
		return
	}
	v.addError(&ValidationError{
		Kind: "InstanceGroup",
		Name: cloudGroup.InstanceGroup.Name,
		Message: fmt.Sprintf("InstanceGroup %q did not have enough nodes %d vs %d",
			cloudGroup.InstanceGroup.Name,
			numNodes,
			cloudGroup.TargetSize),
		InstanceGroup: cloudGroup.InstanceGroup,
	})
	v.reportGroupFailures(ctx, failureReporter, cloudGroup)
}

func (v *ValidationCluster) validateNodes(ctx context.Context, cloudGroups map[string]*cloudinstances.CloudInstanceGroup, groups []*kops.InstanceGroup, shouldValidateInstanceGroup func(ig *kops.InstanceGroup) bool, toleratedNodes map[string]bool, failureReporter cloudinstances.GroupFailureReporter) ([]v1.Node, map[string]*kops.InstanceGroup) {
	var readyNodes []v1.Node
	groupsSeen := map[string]bool{}
	nodeInstanceGroupMapping := map[string]*kops.InstanceGroup{}

	for _, cloudGroup := range cloudGroups {
		if cloudGroup.InstanceGroup != nil && !shouldValidateInstanceGroup(cloudGroup.InstanceGroup) {
			continue
		}

		var allMembers []*cloudinstances.CloudInstance
		allMembers = append(allMembers, cloudGroup.Ready...)
		allMembers = append(allMembers, cloudGroup.NeedUpdate...)

		groupsSeen[cloudGroup.InstanceGroup.Name] = true
		v.validateGroupSize(ctx, cloudGroup, failureReporter)

		for _, member := range allMembers {
			node := member.Node

			if node == nil {
				nodeExpectedToJoin := true
				if cloudGroup.InstanceGroup.Spec.Role.HasBastion() {
					// bastion nodes don't join the cluster
					nodeExpectedToJoin = false
				}
				if member.State == cloudinstances.WarmPool {
					nodeExpectedToJoin = false
				}

				if member.Status == cloudinstances.CloudInstanceStatusDetached {
					nodeExpectedToJoin = false
				}

				if nodeExpectedToJoin && !toleratedNodes[member.ID] {
					v.addError(&ValidationError{
						Kind:          "Machine",
						Name:          member.ID,
						Message:       fmt.Sprintf("machine %q has not yet joined cluster", member.ID),
						InstanceGroup: cloudGroup.InstanceGroup,
					})
				}
				continue
			}

			nodeInstanceGroupMapping[node.Name] = cloudGroup.InstanceGroup

			role := cloudGroup.InstanceGroup.Spec.Role.ToLowerString()
			if role == "" {
				role = "node"
			}

			n := &ValidationNode{
				Name:     node.Name,
				Zone:     node.ObjectMeta.Labels[v1.LabelTopologyZone],
				Hostname: node.ObjectMeta.Labels[v1.LabelHostname],
				Role:     role,
				Status:   getNodeReadyStatus(node),
			}

			ready := isNodeReady(node)
			if ready {
				readyNodes = append(readyNodes, *node)
			}

			// Composite roles such as "apiserver_scheduler" have no single name to match, so
			// decide from the instance group: anything running an API server, and worker
			// nodes, must be ready.
			ig := cloudGroup.InstanceGroup
			if !ig.RunsAPIServer() && !ig.Spec.Role.HasNode() && ig.Spec.Role != "" {
				klog.Warningf("ignoring node with role %q", n.Role)
				continue
			}

			if !ready && !toleratedNodes[node.Name] {
				v.addError(&ValidationError{
					Kind:          "Node",
					Name:          node.Name,
					Message:       fmt.Sprintf("node %q of role %q is not ready", node.Name, n.Role),
					InstanceGroup: cloudGroup.InstanceGroup,
				})
			}

			v.Nodes = append(v.Nodes, n)
		}
	}

	for _, ig := range groups {
		if !shouldValidateInstanceGroup(ig) {
			continue
		}

		if !groupsSeen[ig.Name] {
			v.addError(&ValidationError{
				Kind:          "InstanceGroup",
				Name:          ig.Name,
				Message:       fmt.Sprintf("InstanceGroup %q is missing from the cloud provider", ig.Name),
				InstanceGroup: ig,
			})
		}
	}

	return readyNodes, nodeInstanceGroupMapping
}
