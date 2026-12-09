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
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/blang/semver/v4"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/kops/util"
	"k8s.io/kops/pkg/featureflag"
	"k8s.io/kops/pkg/util/subnet"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/vfs"
)

// legacy contains validation functions that don't match the apimachinery style

// ValidateCluster is responsible for checking the validity of the Cluster spec
func ValidateCluster(c *kops.Cluster, strict bool, vfsContext *vfs.VFSContext) field.ErrorList {
	fieldSpec := field.NewPath("spec")
	allErrs := field.ErrorList{}

	// KubernetesVersion
	// This is one case we return the error because a large part of the rest of the validation logic depends on a valid kubernetes version.

	var k8sVersion *semver.Version
	var err error
	if c.Spec.KubernetesVersion == "" {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubernetesVersion"), ""))
		return allErrs
	} else {
		k8sVersion, err = util.ParseKubernetesVersion(c.Spec.KubernetesVersion)
		if err != nil {
			allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubernetesVersion"), c.Spec.KubernetesVersion, "unable to determine kubernetes version"))
			return allErrs
		}
	}

	if strict && c.Spec.Kubelet == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubelet"), "kubelet not configured"))
	}
	if strict && c.Spec.ControlPlaneKubelet == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("controlPlaneKubelet"), "controlPlaneKubelet not configured"))
	}
	if strict && c.Spec.KubeControllerManager == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubeControllerManager"), "kubeControllerManager not configured"))
	}
	if strict && c.Spec.KubeDNS == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubeDNS"), "kubeDNS not configured"))
	}
	if strict && c.Spec.KubeScheduler == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubeScheduler"), "kubeScheduler not configured"))
	}
	if strict && c.Spec.KubeAPIServer == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubeAPIServer"), "kubeAPIServer not configured"))
	}
	if strict && c.Spec.KubeProxy == nil {
		allErrs = append(allErrs, field.Required(fieldSpec.Child("kubeProxy"), "kubeProxy not configured"))
	}

	var nonMasqueradeCIDR *net.IPNet
	var serviceClusterIPRange *net.IPNet

	if c.Spec.Networking.NonMasqueradeCIDR != "" {
		_, nonMasqueradeCIDR, _ = net.ParseCIDR(c.Spec.Networking.NonMasqueradeCIDR)
	}
	if c.Spec.Networking.ServiceClusterIPRange != "" {
		_, serviceClusterIPRange, _ = net.ParseCIDR(c.Spec.Networking.ServiceClusterIPRange)
	}

	// Check ClusterCIDR
	if c.Spec.KubeControllerManager != nil {
		var clusterCIDR *net.IPNet
		clusterCIDRString := c.Spec.KubeControllerManager.ClusterCIDR
		if clusterCIDRString != "" {
			_, clusterCIDR, err = net.ParseCIDR(clusterCIDRString)
			if err != nil {
				allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubeControllerManager", "clusterCIDR"), clusterCIDRString, "cluster had an invalid kubeControllerManager.clusterCIDR"))
			} else if nonMasqueradeCIDR != nil && !subnet.BelongsTo(nonMasqueradeCIDR, clusterCIDR) {
				allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubeControllerManager", "clusterCIDR"), fmt.Sprintf("kubeControllerManager.clusterCIDR %q must be a subnet of nonMasqueradeCIDR %q", clusterCIDRString, c.Spec.Networking.NonMasqueradeCIDR)))
			}
		}
	}

	// check the custom kubedns options are valid
	if c.Spec.KubeDNS != nil {
		if c.Spec.KubeDNS.ServerIP != "" {
			address := c.Spec.KubeDNS.ServerIP
			ip := net.ParseIP(address)
			if ip == nil {
				allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubeDNS", "serverIP"), address, "Cluster had an invalid kubeDNS.serverIP"))
			} else {
				if serviceClusterIPRange != nil && !serviceClusterIPRange.Contains(ip) {
					allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubeDNS", "serverIP"), fmt.Sprintf("ServiceClusterIPRange %q must contain the DNS Server IP %q", c.Spec.Networking.ServiceClusterIPRange, address)))
				}
				if !featureflag.ExperimentalClusterDNS.Enabled() {
					if isExperimentalClusterDNS(c.Spec.Kubelet, c.Spec.KubeDNS) {
						allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubelet", "clusterDNS"), "Kubelet ClusterDNS did not match cluster kubeDNS.serverIP or nodeLocalDNS.localIP"))
					}
					if isExperimentalClusterDNS(c.Spec.ControlPlaneKubelet, c.Spec.KubeDNS) {
						allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("controlPlaneKubelet", "clusterDNS"), "ControlPlaneKubelet ClusterDNS did not match cluster kubeDNS.serverIP or nodeLocalDNS.localIP"))
					}
				}
			}

			// check that NodeLocalDNS addon is configured correctly
			if c.Spec.KubeDNS.NodeLocalDNS != nil && fi.ValueOf(c.Spec.KubeDNS.NodeLocalDNS.Enabled) {
				if c.Spec.KubeDNS.Provider != "CoreDNS" && c.Spec.KubeDNS.Provider != "" {
					allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubeDNS", "provider"), "KubeDNS provider must be set to CoreDNS if NodeLocalDNS addon is enabled"))
				}

				allErrs = append(allErrs, validateNodeLocalDNS(&c.Spec, fieldSpec.Child("spec"))...)
			}
		}

		// check the nameservers are valid
		for i, x := range c.Spec.KubeDNS.UpstreamNameservers {
			if ip := net.ParseIP(x); ip == nil {
				allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubeDNS", "upstreamNameservers").Index(i), x, "Invalid nameserver given, should be a valid ip address"))
			}
		}

		// check the stubdomain if any
		for domain, nameservers := range c.Spec.KubeDNS.StubDomains {
			if len(nameservers) <= 0 {
				allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubeDNS", "stubDomains").Key(domain), domain, "No nameservers specified for the stub domain"))
			}
			for i, x := range nameservers {
				if ip := net.ParseIP(x); ip == nil {
					allErrs = append(allErrs, field.Invalid(fieldSpec.Child("kubeDNS", "stubDomains").Key(domain).Index(i), x, "Invalid nameserver given, should be a valid ip address"))
				}
			}
		}
	}

	// Check CloudProvider
	{

		var k8sCloudProvider string
		switch c.GetCloudProvider() {
		case kops.CloudProviderAWS:
			k8sCloudProvider = "aws"
		case kops.CloudProviderGCE:
			k8sCloudProvider = "gce"
		case kops.CloudProviderDO:
			k8sCloudProvider = "external"
		case kops.CloudProviderHetzner:
			k8sCloudProvider = "external"
		case kops.CloudProviderOpenstack:
			k8sCloudProvider = "openstack"
		case kops.CloudProviderAzure:
			k8sCloudProvider = "azure"
		case kops.CloudProviderScaleway:
			k8sCloudProvider = "external"
		case kops.CloudProviderLinode:
			k8sCloudProvider = "external"
		default:
			// We already added an error above
			k8sCloudProvider = "ignore"
		}

		if k8sCloudProvider != "ignore" {
			if c.Spec.Kubelet != nil && (strict || c.Spec.Kubelet.CloudProvider != "") {
				if c.Spec.Kubelet.CloudProvider != "external" && k8sCloudProvider != c.Spec.Kubelet.CloudProvider {
					allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubelet", "cloudProvider"), "Did not match cluster cloudProvider"))
				}
			}
			if c.Spec.ControlPlaneKubelet != nil && (strict || c.Spec.ControlPlaneKubelet.CloudProvider != "") {
				if c.Spec.ControlPlaneKubelet.CloudProvider != "external" && k8sCloudProvider != c.Spec.ControlPlaneKubelet.CloudProvider {
					allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("controlPlaneKubelet", "cloudProvider"), "Did not match cluster cloudProvider"))
				}
			}
			if c.Spec.KubeAPIServer != nil && (strict || c.Spec.KubeAPIServer.CloudProvider != "") {
				if k8sVersion != nil && k8sVersion.LT(semver.MustParse("1.33.0-alpha.3")) {
					if c.Spec.KubeAPIServer.CloudProvider != "external" && k8sCloudProvider != c.Spec.KubeAPIServer.CloudProvider {
						allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubeAPIServer", "cloudProvider"), "Did not match cluster cloudProvider"))
					}
				}
			}
			if c.Spec.KubeControllerManager != nil && (strict || c.Spec.KubeControllerManager.CloudProvider != "") {
				if c.Spec.KubeControllerManager.CloudProvider != "external" && k8sCloudProvider != c.Spec.KubeControllerManager.CloudProvider {
					allErrs = append(allErrs, field.Forbidden(fieldSpec.Child("kubeControllerManager", "cloudProvider"), "Did not match cluster cloudProvider"))
				}
			}
		}
	}

	allErrs = append(allErrs, newValidateCluster(c, strict)...)

	said := c.Spec.ServiceAccountIssuerDiscovery
	allErrs = append(allErrs, validateServiceAccountIssuerDiscovery(c, said, fieldSpec.Child("serviceAccountIssuerDiscovery"), vfsContext)...)

	return allErrs
}

func validateServiceAccountIssuerDiscovery(c *kops.Cluster, said *kops.ServiceAccountIssuerDiscoveryConfig, fieldSpec *field.Path, vfsContext *vfs.VFSContext) field.ErrorList {
	if said == nil {
		return nil
	}
	allErrs := field.ErrorList{}
	discoveryStore := said.DiscoveryStore
	discoveryService := said.DiscoveryService

	if discoveryStore != "" && discoveryService != nil {
		bothField := fieldSpec.Child("discoveryStore")
		allErrs = append(allErrs, field.Forbidden(bothField, "Only one of discoveryStore or discoveryService may be specified"))
	}

	if discoveryStore != "" {
		saidStoreField := fieldSpec.Child("serviceAccountIssuerDiscovery", "discoveryStore")
		base, err := vfsContext.BuildVfsPath(discoveryStore)
		if err != nil {
			allErrs = append(allErrs, field.Invalid(saidStoreField, discoveryStore, "not a valid VFS path"))
		} else {
			switch base := base.(type) {
			case *vfs.S3Path:
				// S3 bucket should not contain dots because of the wildcard certificate
				if strings.Contains(base.Bucket(), ".") {
					allErrs = append(allErrs, field.Invalid(saidStoreField, discoveryStore, "Bucket name cannot contain dots"))
				}
			case *vfs.GSPath:
				// No known restrictions currently. Added here to avoid falling into the default catch all below.
			case *vfs.MemFSPath:
				// memfs is ok for tests; not OK otherwise
				if !base.IsClusterReadable() {
					// (If this _is_ a test, we should call MarkClusterReadable)
					allErrs = append(allErrs, field.Invalid(saidStoreField, discoveryStore, "S3 is the only supported VFS for discoveryStore"))
				}
			default:
				allErrs = append(allErrs, field.Invalid(saidStoreField, discoveryStore, "S3 is the only supported VFS for discoveryStore"))
			}
		}
	}

	if discoveryService != nil {
		saidServiceField := fieldSpec.Child("serviceAccountIssuerDiscovery", "discoveryService", "url")
		if discoveryService.URL == "" {
			allErrs = append(allErrs, field.Required(saidServiceField, "discoveryService URL must be specified"))
		}
	}

	if said.EnableAWSOIDCProvider {
		enableOIDCField := fieldSpec.Child("serviceAccountIssuerDiscovery", "enableAWSOIDCProvider")
		if discoveryStore == "" && discoveryService == nil {
			allErrs = append(allErrs, field.Forbidden(enableOIDCField, "AWS OIDC Provider requires a discoveryStore or discoveryService to be set"))
		}
	}

	return allErrs
}

// DeepValidate is responsible for validating the instancegroups within the cluster spec
func DeepValidate(c *kops.Cluster, groups []*kops.InstanceGroup, strict bool, vfsContext *vfs.VFSContext, cloud fi.Cloud) error {
	if errs := ValidateCluster(c, strict, vfsContext); len(errs) != 0 {
		return errs.ToAggregate()
	}

	if len(groups) == 0 {
		return fmt.Errorf("must configure at least one InstanceGroup")
	}

	controlPlaneGroupCount := 0
	nodeGroupCount := 0
	apiServerGroupCount := 0
	etcdGroupCount := 0
	kcmGroupCount := 0
	schedulerGroupCount := 0
	splitRoleCount := 0
	for _, g := range groups {
		if g.IsControlPlane() {
			controlPlaneGroupCount++
		}
		if g.Spec.Role.HasNode() {
			nodeGroupCount++
		}
		if g.RunsAPIServer() {
			apiServerGroupCount++
		}
		if g.RunsEtcd() {
			etcdGroupCount++
		}
		if g.RunsKubeControllerManager() {
			kcmGroupCount++
		}
		if g.RunsScheduler() {
			schedulerGroupCount++
		}
		if g.Spec.Role.HasEtcd() || g.Spec.Role.HasScheduler() || g.Spec.Role.HasKubeControllerManager() {
			splitRoleCount++
		}
	}

	if controlPlaneGroupCount > 0 && splitRoleCount > 0 {
		return fmt.Errorf("cannot have both ControlPlane/Master InstanceGroups and split control plane InstanceGroups (Etcd, KubeControllerManager, Scheduler)")
	}

	if controlPlaneGroupCount == 0 && (apiServerGroupCount == 0 || etcdGroupCount == 0 || kcmGroupCount == 0 || schedulerGroupCount == 0) {
		return fmt.Errorf("must configure either a ControlPlane InstanceGroup or separate APIServer, Etcd, KubeControllerManager, and Scheduler InstanceGroups")
	}

	if nodeGroupCount == 0 {
		return fmt.Errorf("must configure at least one Node InstanceGroup")
	}

	if err := validateInstanceGroupRoleCombinations(c, groups); err != nil {
		return err
	}

	if err := validateWellKnownServiceCoverage(c, groups); err != nil {
		return err
	}

	if err := validateHostedComponentCoverage(c, groups); err != nil {
		return err
	}

	if err := validateEtcdMemberGroups(c, groups); err != nil {
		return err
	}

	// On GCE, nodes find kops-controller (and, without a load balancer for the internal API,
	// the API server) through DNS records that only dns-controller publishes, and dns-controller
	// only runs on ControlPlane instances. A control plane split into separate instance groups
	// therefore has nowhere to run it, and nodes could never join. With
	// topology.dns.type=None nothing needs publishing: nodes reach the API server and
	// kops-controller through load balancers.
	if c.GetCloudProvider() == kops.CloudProviderGCE && controlPlaneGroupCount == 0 && c.PublishesDNSRecords() {
		return fmt.Errorf("on GCE, a control plane without a ControlPlane InstanceGroup requires spec.networking.topology.dns.type=None, because dns-controller only runs on ControlPlane instances")
	}

	for _, g := range groups {
		errs := CrossValidateInstanceGroup(g, c, cloud, strict)

		// Additional cloud-specific validation rules
		if c.GetCloudProvider() != kops.CloudProviderAWS && len(g.Spec.Volumes) > 0 {
			errs = append(errs, field.Forbidden(field.NewPath("spec", "volumes"), "instancegroup volumes are only available with aws at present"))
		}

		if len(errs) != 0 {
			return errs.ToAggregate()
		}
	}

	return nil
}

func isExperimentalClusterDNS(k *kops.KubeletConfigSpec, dns *kops.KubeDNSConfig) bool {
	return k != nil && k.ClusterDNS != dns.ServerIP && dns.NodeLocalDNS != nil && k.ClusterDNS != dns.NodeLocalDNS.LocalIP
}

// validateInstanceGroupRoleCombinations gates instance groups that carry more than one role.
// Only GCE wires up the per-role network tags, load balancer membership and addressing that a
// split control plane needs; on other clouds a composite role would be silently ignored.
func validateInstanceGroupRoleCombinations(c *kops.Cluster, groups []*kops.InstanceGroup) error {
	for _, g := range groups {
		if len(g.Spec.Role.Roles()) < 2 {
			continue
		}
		if c.GetCloudProvider() != kops.CloudProviderGCE {
			return fmt.Errorf("InstanceGroup %q combines several roles, which is only supported on GCE", g.ObjectMeta.Name)
		}
	}
	return nil
}

// validateWellKnownServiceCoverage checks that something in the cluster serves each endpoint the
// cluster cannot work without. Instance groups that do not set spec.servesWellKnownServices
// derive it from their roles, so this passes for any cluster that predates the field.
func validateWellKnownServiceCoverage(c *kops.Cluster, groups []*kops.InstanceGroup) error {
	served := map[kops.WellKnownService]int{}
	for _, g := range groups {
		for _, service := range g.ServedWellKnownServices() {
			served[service]++
		}
	}

	required := []kops.WellKnownService{
		kops.WellKnownServiceKubeAPIServerInternal,
		kops.WellKnownServiceKopsController,
		kops.WellKnownServiceEtcdMain,
	}
	// Only require an externally reachable API server when the cluster actually exposes one.
	if c.Spec.API.LoadBalancer != nil || c.Spec.API.DNS != nil {
		required = append(required, kops.WellKnownServiceKubeAPIServerExternal)
	}

	for _, service := range required {
		if served[service] == 0 {
			return fmt.Errorf("no InstanceGroup serves the %q endpoint; set spec.servesWellKnownServices on the InstanceGroup that should", service)
		}
	}

	return nil
}

// validateHostedComponentCoverage checks that every component the cluster will install is hosted
// somewhere. kOps schedules these rather than running them as static pods, placing them by node
// label, so a component no instance group claims is never scheduled at all.
//
// Only checked once an instance group configures spec.hostedComponents. Until then every
// instance group with an API server claims every component, so there is nothing to get wrong.
func validateHostedComponentCoverage(c *kops.Cluster, groups []*kops.InstanceGroup) error {
	explicit := false
	for _, g := range groups {
		if g.Spec.HostedComponents != nil {
			explicit = true
			break
		}
	}
	if !explicit {
		return nil
	}

	hosted := map[kops.ClusterComponent]bool{}
	for _, g := range groups {
		for _, component := range g.Spec.HostedComponents {
			hosted[component] = true
		}
	}

	// kops-channels installs the addons and kops-controller signs certificates and labels
	// nodes; a cluster cannot come up without either.
	required := []kops.ClusterComponent{
		kops.ClusterComponentKopsChannel,
		kops.ClusterComponentKopsController,
	}
	if c.Spec.ExternalCloudControllerManager != nil {
		required = append(required, kops.ClusterComponentCloudControllerManager)
	}
	if c.Spec.CertManager != nil && fi.ValueOf(c.Spec.CertManager.Enabled) &&
		(c.Spec.CertManager.Managed == nil || fi.ValueOf(c.Spec.CertManager.Managed)) {
		required = append(required, kops.ClusterComponentCertManager)
	}

	for _, component := range required {
		if !hosted[component] {
			return fmt.Errorf("no InstanceGroup hosts the %q component; add it to spec.hostedComponents on the InstanceGroup that should run it", component)
		}
	}

	// Nodes bootstrap through the kops-controller endpoint, whose load balancer routes to the
	// instance groups that serve it. Each of those must also run kops-controller, or the load
	// balancer sends bootstrap requests to instances with nothing listening.
	for _, g := range groups {
		if g.ServesWellKnownService(kops.WellKnownServiceKopsController) &&
			!slices.Contains(g.Spec.HostedComponents, kops.ClusterComponentKopsController) {
			return fmt.Errorf("InstanceGroup %q serves the %q endpoint but does not host the %q component; add it to spec.hostedComponents, or set spec.servesWellKnownServices so that it does not serve the endpoint",
				g.Name, kops.WellKnownServiceKopsController, kops.ClusterComponentKopsController)
		}
	}

	return nil
}

// validateEtcdMemberGroups checks that every etcd member is placed on an instance group that
// runs etcd. Membership decides where nodeup runs etcd-manager, but the etcd certificates and
// keypairs are only provided to instance groups whose role runs etcd, so a member on any other
// group could never start.
func validateEtcdMemberGroups(c *kops.Cluster, groups []*kops.InstanceGroup) error {
	byName := make(map[string]*kops.InstanceGroup, len(groups))
	for _, g := range groups {
		byName[g.Name] = g
	}
	for _, etcdCluster := range c.Spec.EtcdClusters {
		for _, member := range etcdCluster.Members {
			name := fi.ValueOf(member.InstanceGroup)
			g, found := byName[name]
			if !found {
				// A missing instance group is reported elsewhere.
				continue
			}
			if !g.RunsEtcd() {
				return fmt.Errorf("etcd cluster %q member %q is placed on InstanceGroup %q, which does not run etcd; use an InstanceGroup with the Etcd or ControlPlane role",
					etcdCluster.Name, member.Name, name)
			}
		}
	}
	return nil
}
