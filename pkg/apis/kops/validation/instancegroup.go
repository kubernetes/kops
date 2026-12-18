/*
Copyright 2017 The Kubernetes Authors.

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
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/kops/pkg/nodeidentity/aws"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	contentvalidation "k8s.io/apimachinery/pkg/api/validate/content"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/util/sets"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/kops/util"
	"k8s.io/kops/pkg/featureflag"
	"k8s.io/kops/pkg/nodelabels"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/awsup"
	"k8s.io/kops/upup/pkg/fi/cloudup/azure"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

// ValidateInstanceGroupName validates that an InstanceGroup name
// is a valid Kubernetes ObjectMeta name (DNS subdomain).
func ValidateInstanceGroupName(name string, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if name == "" {
		allErrs = append(allErrs, field.Required(fldPath, ""))
		return allErrs
	}
	for _, msg := range apivalidation.NameIsDNSSubdomain(name, false) {
		allErrs = append(allErrs, field.Invalid(fldPath, name, msg))
	}
	return allErrs
}

// ValidateInstanceGroup is responsible for validating the configuration of a instancegroup
func ValidateInstanceGroup(g *kops.InstanceGroup, cloud fi.Cloud, strict bool) field.ErrorList {
	allErrs := field.ErrorList{}

	if g.ObjectMeta.Name == "" {
		allErrs = append(allErrs, field.Required(field.NewPath("objectMeta", "name"), ""))
	}

	allErrs = append(allErrs, validateInstanceGroupRoles(g)...)
	allErrs = append(allErrs, validateServices(g)...)
	allErrs = append(allErrs, validateComponents(g)...)

	if g.Spec.Tenancy != "" {
		tenancy := ec2types.Tenancy(g.Spec.Tenancy)
		allErrs = append(allErrs, IsValidValue(field.NewPath("spec", "tenancy"), &tenancy, ec2types.Tenancy("").Values())...)
	}

	if strict && g.Spec.Manager == kops.InstanceManagerCloudGroup {
		if g.Spec.MaxSize == nil {
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "maxSize"), "maxSize must be set"))
		}
		if g.Spec.MinSize == nil {
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "minSize"), "minSize must be set"))
		}
	}

	if g.Spec.MaxSize != nil && g.Spec.MinSize != nil {
		if *g.Spec.MaxSize < *g.Spec.MinSize {
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "maxSize"), "maxSize must be greater than or equal to minSize."))
		}
	}

	if g.Spec.Containerd != nil && g.Spec.Containerd.GVisor != nil && fi.ValueOf(g.Spec.Containerd.GVisor.Enabled) && !g.Spec.Role.HasNode() {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "containerd", "gvisor"), "gVisor can only be enabled on instance groups with role Node"))
	}

	if g.Spec.Kubelet != nil {
		allErrs = append(allErrs, validateClusterDNS(g.Spec.Kubelet.ClusterDNS, field.NewPath("spec", "kubelet", "clusterDNS"))...)
		if g.Spec.Kubelet.CgroupDriver != "" {
			allErrs = append(allErrs, IsValidValue(field.NewPath("spec", "kubelet", "cgroupDriver"), &g.Spec.Kubelet.CgroupDriver, []string{"systemd", "cgroupfs"})...)
		}
		if g.Spec.Kubelet.Packages != nil {
			allErrs = append(allErrs, validateKubeletPackagesConfig(g.Spec.Kubelet.Packages, field.NewPath("spec", "kubelet", "packages"))...)
		}
		allErrs = append(allErrs, validateTaints(g.Spec.Kubelet.Taints, field.NewPath("spec", "kubelet", "taints"))...)
		if g.Spec.Kubelet.NodeLabels != nil {
			allErrs = append(allErrs, validateNodeLabels(g.Spec.Kubelet.NodeLabels, field.NewPath("spec", "kubelet", "nodeLabels"))...)
		}
	}

	if strict && g.Spec.Image == "" {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "image"), "image must be specified."))
	}

	if g.Spec.RootVolume != nil {
		if fi.ValueOf(g.Spec.RootVolume.IOPS) < 0 {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "rootVolume", "iops"), g.Spec.RootVolume.IOPS, "IOPS must be greater than 0"))
		}

		if fi.ValueOf(g.Spec.RootVolume.Throughput) < 0 {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "rootVolume", "throughput"), g.Spec.RootVolume.Throughput, "Throughput must be greater than 0"))
		}
	}

	// check all the hooks are valid in this instancegroup
	for i := range g.Spec.Hooks {
		allErrs = append(allErrs, validateHookSpec(&g.Spec.Hooks[i], field.NewPath("spec", "hooks").Index(i))...)
	}

	// check the fileAssets for this instancegroup are valid
	for i := range g.Spec.FileAssets {
		allErrs = append(allErrs, validateFileAssetSpec(&g.Spec.FileAssets[i], field.NewPath("spec", "fileAssets").Index(i))...)
	}

	for _, UserDataInfo := range g.Spec.AdditionalUserData {
		allErrs = append(allErrs, validateExtraUserData(&UserDataInfo)...)
	}

	// iterate and check the volume specs
	devices := make(map[string]bool)
	for i, x := range g.Spec.Volumes {
		path := field.NewPath("spec", "volumes").Index(i)

		allErrs = append(allErrs, validateVolumeSpec(path, x)...)

		// check the device name has not been used already. An empty device is
		// reported as required by validateVolumeSpec, so it is not a duplicate.
		if x.Device != "" && devices[x.Device] {
			allErrs = append(allErrs, field.Duplicate(path.Child("device"), x.Device))
		}

		devices[x.Device] = true
	}

	// Iterate and check the volume mount specs. A device may be mounted at several paths.
	mountByDevice := make(map[string]kops.VolumeMountSpec)
	mountPaths := make(map[string]bool)
	for i, x := range g.Spec.VolumeMounts {
		path := field.NewPath("spec", "volumeMounts").Index(i)

		mountErrs := validateVolumeMountSpec(path, x)
		allErrs = append(allErrs, mountErrs...)
		// A device holds one filesystem, which is read-only at all of its mount points or at none.
		// Only mounts that are valid on their own are compared.
		if len(mountErrs) == 0 {
			if existing, found := mountByDevice[x.Device]; !found {
				mountByDevice[x.Device] = x
			} else {
				if x.Filesystem != existing.Filesystem {
					allErrs = append(allErrs, field.Invalid(path.Child("filesystem"), x.Filesystem, fmt.Sprintf("device %q is mounted as %q by another volume mount", x.Device, existing.Filesystem)))
				}
				if slices.Contains(x.MountOptions, "ro") != slices.Contains(existing.MountOptions, "ro") {
					allErrs = append(allErrs, field.Invalid(path.Child("mountOptions"), x.MountOptions, fmt.Sprintf("device %q must be mounted with \"ro\" by all of its volume mounts or by none", x.Device)))
				}
			}
		}
		if x.Path != "" && mountPaths[x.Path] {
			allErrs = append(allErrs, field.Duplicate(path.Child("path"), x.Path))
		}

		mountPaths[x.Path] = true
	}

	allErrs = append(allErrs, validateInstanceProfile(g.Spec.IAM, field.NewPath("spec", "iam"))...)

	for i, sysctlParameter := range g.Spec.SysctlParameters {
		if !strings.ContainsRune(sysctlParameter, '=') {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "sysctlParameters").Index(i), sysctlParameter, "must contain a \"=\" character"))
		}
	}

	if g.Spec.RollingUpdate != nil {
		allErrs = append(allErrs, validateRollingUpdate(g.Spec.RollingUpdate, field.NewPath("spec", "rollingUpdate"), g.Spec.Role.HasControlPlane())...)
	}

	if g.Spec.NodeLabels != nil {
		allErrs = append(allErrs, validateNodeLabels(g.Spec.NodeLabels, field.NewPath("spec", "nodeLabels"))...)
	}

	if g.Spec.CloudLabels != nil {
		allErrs = append(allErrs, validateIGCloudLabels(g, field.NewPath("spec", "cloudLabels"))...)
	}

	if cloud != nil {
		switch cloud.ProviderID() {
		case kops.CloudProviderAWS:
			allErrs = append(allErrs, awsValidateInstanceGroup(g, cloud.(awsup.AWSCloud))...)
		case kops.CloudProviderGCE:
			allErrs = append(allErrs, gceValidateInstanceGroup(g, cloud.(gce.GCECloud))...)
		}
	}

	for i, lb := range g.Spec.ExternalLoadBalancers {
		path := field.NewPath("spec", "externalLoadBalancers").Index(i)

		allErrs = append(allErrs, validateExternalLoadBalancer(&lb, path)...)
	}

	allErrs = append(allErrs, IsValidValue(field.NewPath("spec", "updatePolicy"), g.Spec.UpdatePolicy, []string{kops.UpdatePolicyAutomatic, kops.UpdatePolicyExternal})...)

	taintKeys := sets.NewString()
	for i, taint := range g.Spec.Taints {
		path := field.NewPath("spec", "taints").Index(i)
		allErrs = append(allErrs, validateTaint(taint, path)...)
		if taintKeys.Has(taint) {
			allErrs = append(allErrs, field.Duplicate(path, taint))
		} else {
			taintKeys.Insert(taint)
		}
	}

	return allErrs
}

func validateTaints(taints []string, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	for i, taint := range taints {
		allErrs = append(allErrs, validateTaint(taint, fldPath.Index(i))...)
	}
	return allErrs
}

// validateTaint checks a "key=value:Effect" or "key:Effect" taint. The kubelet does not start with
// an invalid key, value or effect, and the API server refuses a node whose taint has no effect.
func validateTaint(taint string, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	parsed, err := util.ParseTaint(taint)
	if err != nil {
		return append(allErrs, field.Invalid(fldPath, taint, "taint must be of the form key=value:Effect or key:Effect"))
	}

	effects := []string{
		string(corev1.TaintEffectNoSchedule),
		string(corev1.TaintEffectPreferNoSchedule),
		string(corev1.TaintEffectNoExecute),
	}
	effect := parsed["effect"]
	if effect == "" {
		// With no ":", the whole string is parsed as the key, so the key and value are not checked.
		return append(allErrs, field.Invalid(fldPath, taint, fmt.Sprintf("taint has no effect: it must be of the form key=value:Effect or key:Effect, where Effect is one of %s", strings.Join(effects, ", "))))
	}
	if !slices.Contains(effects, effect) {
		allErrs = append(allErrs, field.Invalid(fldPath, taint, fmt.Sprintf("unknown taint effect %q: it must be one of %s", effect, strings.Join(effects, ", "))))
	}

	if msgs := utilvalidation.IsQualifiedName(parsed["key"]); len(msgs) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, taint, fmt.Sprintf("invalid taint key %q: %s", parsed["key"], strings.Join(msgs, "; "))))
	}
	if msgs := utilvalidation.IsValidLabelValue(parsed["value"]); len(msgs) > 0 {
		allErrs = append(allErrs, field.Invalid(fldPath, taint, fmt.Sprintf("invalid taint value %q: %s", parsed["value"], strings.Join(msgs, "; "))))
	}

	return allErrs
}

// validateNodeTaints checks that the node taints of the instance group are unique by key and
// effect. The API server refuses a node that has two taints with the same key and effect, also when
// their values are different.
func validateNodeTaints(g *kops.InstanceGroup, cluster *kops.Cluster) field.ErrorList {
	allErrs := field.ErrorList{}

	type taintSource struct {
		description string
		fldPath     *field.Path
		taints      []string
	}
	sources := []taintSource{{
		description: "the taints that kOps adds to the instance group",
		taints:      nodelabels.BuildMandatoryTaints(g),
	}}
	if g.IsControlPlane() && cluster.Spec.ControlPlaneKubelet != nil {
		sources = append(sources, taintSource{
			description: "spec.controlPlaneKubelet.taints of the cluster",
			fldPath:     field.NewPath("spec", "controlPlaneKubelet", "taints"),
			taints:      cluster.Spec.ControlPlaneKubelet.Taints,
		})
	}
	if cluster.Spec.Kubelet != nil {
		sources = append(sources, taintSource{
			description: "spec.kubelet.taints of the cluster",
			fldPath:     field.NewPath("spec", "kubelet", "taints"),
			taints:      cluster.Spec.Kubelet.Taints,
		})
	}
	sources = append(sources, taintSource{
		description: "spec.taints of the instance group",
		fldPath:     field.NewPath("spec", "taints"),
		taints:      g.Spec.Taints,
	})
	if g.Spec.Kubelet != nil {
		sources = append(sources, taintSource{
			description: "spec.kubelet.taints of the instance group",
			fldPath:     field.NewPath("spec", "kubelet", "taints"),
			taints:      g.Spec.Kubelet.Taints,
		})
	}

	type seenTaint struct {
		taint       string
		description string
	}
	seen := make(map[string]seenTaint)
	for _, source := range sources {
		for i, taint := range source.taints {
			parsed, err := util.ParseTaint(taint)
			if err != nil || parsed["effect"] == "" {
				// validateTaint reports the taints that are not valid.
				continue
			}

			keyAndEffect := parsed["key"] + ":" + parsed["effect"]
			first, found := seen[keyAndEffect]
			if !found {
				seen[keyAndEffect] = seenTaint{taint: taint, description: source.description}
				continue
			}
			if first.taint == taint {
				// The node gets a taint only once when the same taint is in more than one list.
				continue
			}

			duplicate := field.Duplicate(source.fldPath.Index(i), taint)
			duplicate.Detail = fmt.Sprintf("taint has the same key and effect as %q in %s; a node cannot have two taints with the same key and effect", first.taint, first.description)
			allErrs = append(allErrs, duplicate)
		}
	}

	return allErrs
}

// validateVolumeSpec is responsible for checking a volume spec is ok
func validateVolumeSpec(path *field.Path, v kops.VolumeSpec) field.ErrorList {
	allErrs := field.ErrorList{}

	if v.Device == "" {
		allErrs = append(allErrs, field.Required(path.Child("device"), "device name required"))
	}
	if v.Size <= 0 {
		allErrs = append(allErrs, field.Invalid(path.Child("size"), v.Size, "must be greater than zero"))
	}

	return allErrs
}

// validateVolumeMountSpec is responsible for checking the volume mount is ok
func validateVolumeMountSpec(path *field.Path, spec kops.VolumeMountSpec) field.ErrorList {
	allErrs := field.ErrorList{}

	if spec.Device == "" {
		allErrs = append(allErrs, field.Required(path.Child("device"), "device name required"))
	}
	if spec.Filesystem == "" {
		allErrs = append(allErrs, field.Required(path.Child("filesystem"), "filesystem type required"))
	}
	if spec.Path == "" {
		allErrs = append(allErrs, field.Required(path.Child("path"), "mount path required"))
	}
	allErrs = append(allErrs, IsValidValue(path.Child("filesystem"), &spec.Filesystem, kops.SupportedFilesystems)...)

	return allErrs
}

// ValidateInstanceGroupUpdate validates the changes to an existing instance group.
func ValidateInstanceGroupUpdate(g, old *kops.InstanceGroup) field.ErrorList {
	allErrs := field.ErrorList{}

	// Karpenter and cloud group instance groups have no migration path between them.
	if instanceManager(g) != instanceManager(old) {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "manager"), "cannot be changed"))
	}

	return allErrs
}

// instanceManager returns the manager of an instance group, which is CloudGroup when not set.
func instanceManager(g *kops.InstanceGroup) kops.InstanceManager {
	if g.Spec.Manager == "" {
		return kops.InstanceManagerCloudGroup
	}
	return g.Spec.Manager
}

// CrossValidateInstanceGroup performs validation of the instance group, including that it is consistent with the Cluster
// It calls ValidateInstanceGroup, so all that validation is included.
func CrossValidateInstanceGroup(g *kops.InstanceGroup, cluster *kops.Cluster, cloud fi.Cloud, strict bool) field.ErrorList {
	allErrs := ValidateInstanceGroup(g, cloud, strict)

	allErrs = append(allErrs, validateNodeTaints(g, cluster)...)

	if g.Spec.Role.HasControlPlane() {
		allErrs = append(allErrs, ValidateControlPlaneInstanceGroup(g, cluster)...)
	}

	if g.Spec.Role.HasAPIServer() {
		switch cluster.GetCloudProvider() {
		case kops.CloudProviderGCE:
			// Fully supported do nothing.
		case kops.CloudProviderAWS:
			// AWS only supports APIServer if DNS is not set to None
			if cluster.UsesNoneDNS() {
				allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "role"), "APIServer cannot be used with topology.dns.type=None"))
			}
		default:
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "role"), "APIServer role only supported on AWS and GCE"))
		}
	}

	// Check that instance groups are defined in subnets that are defined in the cluster
	{
		clusterSubnets := make(map[string]*kops.ClusterSubnetSpec)
		for i := range cluster.Spec.Networking.Subnets {
			s := &cluster.Spec.Networking.Subnets[i]
			clusterSubnets[s.Name] = s
		}

		for i, z := range g.Spec.Subnets {
			if clusterSubnets[z] == nil {
				allErrs = append(allErrs, field.NotFound(field.NewPath("spec", "networking", "subnets").Index(i), z))
			}
		}
	}

	if cluster.GetCloudProvider() == kops.CloudProviderGCE {
		if len(g.Spec.AdditionalUserData) > 0 && gce.UseStartupScript(cluster.Spec.CloudProvider.GCE, g) {
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "additionalUserData"), "additionalUserData requires cloud-init (user-data) and cannot be used when GCE useStartupScript is set to true"))
		}
		allErrs = append(allErrs, gceCrossValidateInstanceGroup(g, cluster)...)
	}

	if fi.ValueOf(g.Spec.NestedVirtualization) && cluster.GetCloudProvider() != kops.CloudProviderGCE {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "nestedVirtualization"), "nested virtualization is only supported on GCE"))
	}

	if cluster.GetCloudProvider() == kops.CloudProviderAzure && g.Spec.RootVolume != nil && g.Spec.RootVolume.Type != nil {
		types := slices.Concat(azure.ManagedOSDiskTypes, azure.EphemeralOSDiskPlacements)
		allErrs = append(allErrs, IsValidValue(field.NewPath("spec", "rootVolume", "type"), g.Spec.RootVolume.Type, types)...)
	}

	if cluster.GetCloudProvider() == kops.CloudProviderAWS {
		if g.Spec.RootVolume != nil && g.Spec.RootVolume.Type != nil {
			allErrs = append(allErrs, IsValidValue(field.NewPath("spec", "rootVolume", "type"), g.Spec.RootVolume.Type, []string{"standard", "gp3", "gp2", "io1", "io2"})...)
		}

		warmPool := cluster.Spec.CloudProvider.AWS.WarmPool.ResolveDefaults(g)
		if warmPool.MaxSize == nil || *warmPool.MaxSize != 0 {
			if !g.Spec.Role.HasNode() && !g.Spec.Role.HasAPIServer() {
				allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "warmPool"), "warm pool only allowed on instance groups with role Node or APIServer"))
			}
			if g.Spec.MaxPrice != nil {
				allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "warmPool"), "warm pool cannot be used with spot instances"))
			}
		}
		if warmPool.MaxSize != nil {
			if *warmPool.MaxSize < 0 {
				allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "warmPool", "maxSize"), *warmPool.MaxSize, "warm pool maxSize cannot be negative"))
			} else if warmPool.MinSize > *warmPool.MaxSize {
				allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "warmPool", "maxSize"), *warmPool.MaxSize, "warm pool maxSize cannot be set to lower than minSize"))
			}
		}
		if warmPool.MinSize < 0 {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "warmPool", "minSize"), warmPool.MinSize, "warm pool minSize cannot be negative"))
		}
	}

	allErrs = append(allErrs, validateKarpenterInstanceGroup(g, cluster)...)

	if g.Spec.Containerd != nil {
		allErrs = append(allErrs, validateContainerdConfig(cluster, g.Spec.Containerd, field.NewPath("spec", "containerd"), false)...)
	}

	return allErrs
}

func validateKarpenterInstanceGroup(g *kops.InstanceGroup, cluster *kops.Cluster) field.ErrorList {
	allErrs := field.ErrorList{}
	if g.Spec.Manager != kops.InstanceManagerKarpenter {
		return allErrs
	}

	if cluster.GetCloudProvider() != kops.CloudProviderAWS {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "manager"), "Karpenter InstanceGroups are only supported on AWS"))
	}
	if !cluster.Spec.Karpenter.IsEnabled() {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "manager"), "Karpenter InstanceGroups require cluster.spec.karpenter.enabled"))
	}
	if !g.Spec.Role.HasNode() {
		allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "role"), "Karpenter InstanceGroups must have role Node"))
	}
	if g.Spec.MaxSize != nil && *g.Spec.MaxSize <= 0 {
		allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "maxSize"), *g.Spec.MaxSize, "must be greater than zero"))
	}
	allErrs = append(allErrs, validateKarpenterAMISelectorImage(g.Spec.Image, field.NewPath("spec", "image"))...)
	allErrs = append(allErrs, validateKarpenterStaticCapacity(g, cluster)...)
	allErrs = append(allErrs, validateKarpenterInstanceRequirements(g)...)
	allErrs = append(allErrs, validateKarpenterVolumes(g)...)
	allErrs = append(allErrs, validateKarpenterEvictionHard(g.Spec.Kubelet, field.NewPath("spec", "kubelet", "evictionHard"))...)
	return allErrs
}

// validateKarpenterVolumes rejects volume settings that would only fail later, inside the cluster.
func validateKarpenterVolumes(g *kops.InstanceGroup) field.ErrorList {
	allErrs := field.ErrorList{}
	for i, volume := range g.Spec.Volumes {
		path := field.NewPath("spec", "volumes").Index(i)

		volumeType := ec2types.VolumeType(volume.Type)
		if volumeType != "" {
			allErrs = append(allErrs, IsValidValue(path.Child("type"), &volumeType, ec2types.VolumeType("").Values())...)
		}

		switch volumeType {
		case ec2types.VolumeTypeIo1, ec2types.VolumeTypeIo2:
			if volume.IOPS != nil && *volume.IOPS < 100 {
				allErrs = append(allErrs, field.Invalid(path.Child("iops"), *volume.IOPS, "must be at least 100 for io1 and io2 volumes"))
			}
		// A volume without a type is a gp3 volume, and Karpenter treats a zero value as unset.
		case "", ec2types.VolumeTypeGp3:
			if iops := fi.ValueOf(volume.IOPS); iops != 0 && iops < 3000 {
				allErrs = append(allErrs, field.Invalid(path.Child("iops"), iops, "must be at least 3000 for gp3 volumes"))
			}
			if throughput := fi.ValueOf(volume.Throughput); throughput != 0 && throughput < 125 {
				allErrs = append(allErrs, field.Invalid(path.Child("throughput"), throughput, "must be at least 125 for gp3 volumes"))
			}
		}
	}
	return allErrs
}

// validateKarpenterEvictionHard validates the hard eviction thresholds that kOps sets in
// EC2NodeClass.spec.kubelet. Karpenter panics on a value that it cannot parse.
func validateKarpenterEvictionHard(kubelet *kops.KubeletConfigSpec, fldPath *field.Path) field.ErrorList {
	if kubelet == nil || kubelet.EvictionHard == nil {
		return nil
	}
	thresholds, err := util.AllocatableEvictionThresholds(*kubelet.EvictionHard)
	if err != nil {
		return field.ErrorList{field.Invalid(fldPath, *kubelet.EvictionHard, err.Error())}
	}
	var allErrs field.ErrorList
	for _, signal := range slices.Sorted(maps.Keys(thresholds)) {
		if !isValidEvictionThreshold(thresholds[signal]) {
			allErrs = append(allErrs, field.Invalid(fldPath, *kubelet.EvictionHard, fmt.Sprintf("%s must be a positive resource quantity or a percentage between 0%% and 100%%", signal)))
		}
	}
	return allErrs
}

// isValidEvictionThreshold returns true if the value is a positive resource quantity or a
// percentage between 0% and 100%. The kubelet does not start with a zero or negative quantity.
func isValidEvictionThreshold(value string) bool {
	if percentage, found := strings.CutSuffix(value, "%"); found {
		// The kubelet disables a threshold only for these two literals, but Karpenter does it for
		// any value that is equal to 100, so another form of 0 or 100 is not accepted.
		if value == "0%" || value == "100%" {
			return true
		}
		p, err := strconv.ParseFloat(percentage, 64)
		// NaN parses without an error and fails both comparisons.
		return err == nil && p > 0 && p < 100
	}
	quantity, err := resource.ParseQuantity(value)
	return err == nil && quantity.Sign() > 0
}

func validateKarpenterInstanceRequirements(g *kops.InstanceGroup) field.ErrorList {
	if g.Spec.MixedInstancesPolicy == nil || g.Spec.MixedInstancesPolicy.InstanceRequirements == nil {
		return nil
	}

	requirements := g.Spec.MixedInstancesPolicy.InstanceRequirements
	requirementsPath := field.NewPath("spec", "mixedInstancesPolicy", "instanceRequirements")
	var allErrs field.ErrorList

	if requirements.CPU != nil {
		minValue, errs := validateKarpenterCPURequirement(requirements.CPU.Min, requirementsPath.Child("cpu", "min"))
		allErrs = append(allErrs, errs...)
		maxValue, errs := validateKarpenterCPURequirement(requirements.CPU.Max, requirementsPath.Child("cpu", "max"))
		allErrs = append(allErrs, errs...)
		allErrs = append(allErrs, validateKarpenterRequirementRange(minValue, maxValue, requirements.CPU.Max, requirementsPath.Child("cpu", "max"))...)
	}

	if requirements.Memory != nil {
		minValue, errs := validateKarpenterMemoryRequirement(requirements.Memory.Min, requirementsPath.Child("memory", "min"), true)
		allErrs = append(allErrs, errs...)
		maxValue, errs := validateKarpenterMemoryRequirement(requirements.Memory.Max, requirementsPath.Child("memory", "max"), false)
		allErrs = append(allErrs, errs...)
		allErrs = append(allErrs, validateKarpenterRequirementRange(minValue, maxValue, requirements.Memory.Max, requirementsPath.Child("memory", "max"))...)
	}

	for i, configuredEntry := range requirements.ExcludedInstanceTypes {
		entryPath := requirementsPath.Child("excludedInstanceTypes").Index(i)
		entry := strings.TrimSpace(configuredEntry)
		if entry == "" {
			allErrs = append(allErrs, field.Invalid(entryPath, configuredEntry, "must not be empty"))
			continue
		}

		value := entry
		if match := karpenterExcludedInstanceFamily.FindStringSubmatch(entry); match != nil {
			value = match[1]
		} else if strings.Contains(entry, "*") {
			allErrs = append(allErrs, field.Invalid(
				entryPath,
				configuredEntry,
				"only an instance type or a \"<family>.*\" family wildcard can be expressed as a NodePool requirement",
			))
			continue
		}
		for _, msg := range contentvalidation.IsLabelValue(value) {
			allErrs = append(allErrs, field.Invalid(entryPath, configuredEntry, msg))
		}
	}
	return allErrs
}

var karpenterExcludedInstanceFamily = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*)\.\*$`)

func validateKarpenterCPURequirement(quantity *resource.Quantity, fldPath *field.Path) (*int64, field.ErrorList) {
	if quantity == nil {
		return nil, nil
	}
	if quantity.Sign() < 0 {
		return nil, field.ErrorList{field.Invalid(fldPath, quantity, "must not be negative")}
	}
	value, ok := quantity.AsInt64()
	if !ok {
		return nil, field.ErrorList{field.Invalid(fldPath, quantity, "must be a whole number")}
	}
	if value > math.MaxInt32 {
		return nil, field.ErrorList{field.Invalid(fldPath, quantity, "is too large")}
	}
	return &value, nil
}

func validateKarpenterMemoryRequirement(quantity *resource.Quantity, fldPath *field.Path, roundUp bool) (*int64, field.ErrorList) {
	if quantity == nil {
		return nil, nil
	}
	if quantity.Sign() < 0 {
		return nil, field.ErrorList{field.Invalid(fldPath, quantity, "must not be negative")}
	}

	const mib = int64(1024 * 1024)
	maxBytes := int64(math.MaxInt32) * mib
	if !roundUp {
		maxBytes += mib - 1
	}
	maxQuantity := resource.NewQuantity(maxBytes, resource.DecimalSI)
	if quantity.Cmp(*maxQuantity) > 0 {
		return nil, field.ErrorList{field.Invalid(fldPath, quantity, "is too large")}
	}

	bytes := quantity.Value()
	value := bytes / mib
	if roundUp && bytes%mib != 0 {
		value++
	}
	return &value, nil
}

func validateKarpenterRequirementRange(minValue, maxValue *int64, maxQuantity *resource.Quantity, maxPath *field.Path) field.ErrorList {
	if maxValue == nil {
		return nil
	}
	if *maxValue == 0 {
		return field.ErrorList{field.Invalid(maxPath, maxQuantity, "must resolve to a positive value")}
	}
	if minValue != nil && *minValue > *maxValue {
		return field.ErrorList{field.Invalid(maxPath, maxQuantity, "must be greater than or equal to min")}
	}
	return nil
}

func validateKarpenterStaticCapacity(g *kops.InstanceGroup, cluster *kops.Cluster) field.ErrorList {
	minPath := field.NewPath("spec", "minSize")

	if g.Spec.MinSize == nil {
		return nil
	}
	if *g.Spec.MinSize <= 0 {
		return field.ErrorList{field.Invalid(minPath, *g.Spec.MinSize, "must be greater than zero for static capacity")}
	}
	if !karpenterStaticCapacityEnabled(cluster) {
		return field.ErrorList{field.Forbidden(minPath, "static capacity requires StaticCapacity=true in cluster.spec.karpenter.featureGates")}
	}
	return nil
}

func karpenterStaticCapacityEnabled(cluster *kops.Cluster) bool {
	if cluster.Spec.Karpenter == nil || cluster.Spec.Karpenter.FeatureGates == "" {
		return true
	}

	enabled := false
	for _, featureGate := range strings.Split(cluster.Spec.Karpenter.FeatureGates, ",") {
		name, value, ok := strings.Cut(featureGate, "=")
		if !ok || strings.TrimSpace(name) != "StaticCapacity" {
			continue
		}
		enabled = strings.EqualFold(strings.TrimSpace(value), "true")
	}
	return enabled
}

func validateKarpenterAMISelectorImage(image string, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	image = strings.TrimSpace(image)
	if image == "" {
		return allErrs
	}
	if strings.Contains(image, "://") {
		return append(allErrs, field.Invalid(fldPath, image, "must be ami-*, ssm:<parameter>, <name>, or <owner>/<name>"))
	}
	if strings.HasPrefix(image, "ami-") {
		return allErrs
	}
	if strings.HasPrefix(image, "ssm:") {
		if strings.TrimPrefix(image, "ssm:") == "" {
			return append(allErrs, field.Invalid(fldPath, image, "ssm image parameter is required"))
		}
		return allErrs
	}

	tokens := strings.SplitN(image, "/", 2)
	if len(tokens) == 2 && (tokens[0] == "" || tokens[1] == "") {
		return append(allErrs, field.Invalid(fldPath, image, "must be ami-*, ssm:<parameter>, <name>, or <owner>/<name>"))
	}
	return allErrs
}

func ValidateControlPlaneInstanceGroup(g *kops.InstanceGroup, cluster *kops.Cluster) field.ErrorList {
	allErrs := field.ErrorList{}
	for _, etcd := range cluster.Spec.EtcdClusters {
		hasEtcd := false
		last := ""
		for _, m := range etcd.Members {
			if fi.ValueOf(m.InstanceGroup) == g.ObjectMeta.Name {
				hasEtcd = true
				break
			} else {
				last = fi.ValueOf(m.InstanceGroup)
			}
		}
		if !hasEtcd {
			allErrs = append(allErrs, field.Forbidden(field.NewPath("spec", "metadata", "name"), fmt.Sprintf("InstanceGroup \"%s\" with role ControlPlane must have a member in etcd (IG: \"%s\") cluster \"%s\"", g.ObjectMeta.Name, last, etcd.Name)))
		}
	}
	return allErrs
}

var validUserDataTypes = []string{
	"text/x-include-once-url",
	"text/x-include-url",
	"text/cloud-config-archive",
	"text/upstart-job",
	"text/cloud-config",
	"text/part-handler",
	"text/x-shellscript",
	"text/cloud-boothook",
}

func validateExtraUserData(userData *kops.UserData) field.ErrorList {
	allErrs := field.ErrorList{}
	fieldPath := field.NewPath("additionalUserData")

	if userData.Name == "" {
		allErrs = append(allErrs, field.Required(fieldPath.Child("name"), "field must be set"))
	}

	if userData.Content == "" {
		allErrs = append(allErrs, field.Required(fieldPath.Child("content"), "field must be set"))
	}

	allErrs = append(allErrs, IsValidValue(fieldPath.Child("type"), &userData.Type, validUserDataTypes)...)

	return allErrs
}

// validateInstanceProfile checks the String values for the AuthProfile
func validateInstanceProfile(v *kops.IAMProfileSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	if v != nil && v.Profile != nil {
		instanceProfileARN := *v.Profile
		parsedARN, err := arn.Parse(instanceProfileARN)
		if err != nil || !strings.HasPrefix(parsedARN.Resource, "instance-profile/") {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("profile"), instanceProfileARN,
				"Instance Group IAM Instance Profile must be a valid aws arn such as arn:aws:iam::123456789012:instance-profile/KopsExampleRole"))
		}
	}
	return allErrs
}

func validateNodeLabels(labels map[string]string, fldPath *field.Path) (allErrs field.ErrorList) {
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		value := labels[key]
		if msgs := utilvalidation.IsQualifiedName(key); len(msgs) > 0 {
			allErrs = append(allErrs, field.Invalid(fldPath, key, fmt.Sprintf("invalid label key %q: %s", key, strings.Join(msgs, "; "))))
		}
		if msgs := utilvalidation.IsValidLabelValue(value); len(msgs) > 0 {
			allErrs = append(allErrs, field.Invalid(fldPath, value, fmt.Sprintf("invalid label value %q for key %q: %s", value, key, strings.Join(msgs, "; "))))
		}
	}
	return allErrs
}

func validateIGCloudLabels(ig *kops.InstanceGroup, fldPath *field.Path) (allErrs field.ErrorList) {
	labels := ig.Spec.CloudLabels
	if labels == nil {
		return allErrs
	}

	genericLabels := make(map[string]string)

	for key, value := range labels {
		if key == aws.CloudTagInstanceGroupName {
			if value != ig.ObjectMeta.Name {
				allErrs = append(allErrs, field.Invalid(fldPath.Child(aws.CloudTagInstanceGroupName), key, "value must match instance group name"))
			}
		} else {
			genericLabels[key] = value
		}
	}

	allErrs = append(allErrs, validateCloudLabels(genericLabels, fldPath)...)

	return allErrs
}

func validateExternalLoadBalancer(lb *kops.LoadBalancerSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}

	if lb.LoadBalancerName != nil && lb.TargetGroupARN != nil {
		allErrs = append(allErrs, field.TooMany(fldPath, 2, 1))
	}

	if lb.LoadBalancerName != nil {
		name := fi.ValueOf(lb.LoadBalancerName)
		if len(name) > 32 {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("loadBalancerName"), name,
				"Load Balancer name must have at most 32 characters"))
		}
	}

	if lb.TargetGroupARN != nil {
		actual := fi.ValueOf(lb.TargetGroupARN)

		parsed, err := arn.Parse(actual)
		if err != nil {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("targetGroupARN"), actual,
				fmt.Sprintf("Target Group ARN must be a valid AWS ARN: %v", err)))
			return allErrs
		}

		resource := strings.Split(parsed.Resource, "/")
		if len(resource) != 3 {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("targetGroupARN"), actual,
				"Target Group ARN resource must be a valid AWS ARN resource such as \"targetgroup/tg-name/1234567890123456\""))
			return allErrs
		}

		kind := resource[0]
		if kind != "targetgroup" {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("targetGroupARN"), kind,
				"Target Group ARN resource type must be \"targetgroup\""))
		}

		name := resource[1]
		if len(name) > 32 {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("targetGroupARN"), name,
				"Target Group ARN resource name must have at most 32 characters"))
		}
	}

	return allErrs
}

// validateInstanceGroupRoles validates spec.role, which is a comma-separated list of roles.
func validateInstanceGroupRoles(g *kops.InstanceGroup) field.ErrorList {
	allErrs := field.ErrorList{}
	rolePath := field.NewPath("spec", "role")

	roles := g.Spec.Role.Roles()
	if len(roles) == 0 {
		allErrs = append(allErrs, field.Required(rolePath, "Role must be set"))
		return allErrs
	}

	// Roles() tolerates stray spaces and empty entries, but much of kOps compares the role
	// value directly (a single-role value is matched as a whole string, and the value is used
	// in state-store paths), so "APIServer " or "APIServer," would be accepted here and then
	// behave as no role at all. Require the plain form.
	for _, entry := range strings.Split(string(g.Spec.Role), kops.RoleSeparator) {
		if entry == "" || entry != strings.TrimSpace(entry) {
			allErrs = append(allErrs, field.Invalid(rolePath, g.Spec.Role,
				"must be a comma-separated list of roles with no spaces or empty entries, for example \"APIServer,Scheduler\""))
			return allErrs
		}
	}

	var supported []string
	for _, role := range kops.AllInstanceGroupRoles {
		supported = append(supported, string(role))
	}

	unsupported := false
	for _, role := range roles {
		if !slices.Contains(kops.AllInstanceGroupRoles, role) {
			allErrs = append(allErrs, field.NotSupported(rolePath, role, supported))
			unsupported = true
		}
	}
	if unsupported {
		// The combination rules below would report confusing follow-on errors.
		return allErrs
	}

	if len(roles) > 1 {
		if !featureflag.ExperimentalRoles.Enabled() {
			allErrs = append(allErrs, field.Forbidden(rolePath,
				"combining roles in one InstanceGroup requires the ExperimentalRoles feature flag"))
		}

		// Node and Bastion groups are not part of the control plane, and ControlPlane already
		// means every control-plane component, so none of them combine with anything.
		for _, role := range []kops.InstanceGroupRole{
			kops.InstanceGroupRoleNode,
			kops.InstanceGroupRoleBastion,
			kops.InstanceGroupRoleControlPlane,
		} {
			if g.Spec.Role.HasRole(role) {
				allErrs = append(allErrs, field.Forbidden(rolePath,
					fmt.Sprintf("the %s role cannot be combined with other roles", role)))
			}
		}
	}

	if g.Spec.Role.HasControlPlane() {
		if len(g.Spec.Subnets) == 0 {
			allErrs = append(allErrs, field.Required(field.NewPath("spec", "subnets"), "controlPlane InstanceGroup must specify at least one Subnet"))
		}
		if fi.ValueOf(g.Spec.MinSize) > 1 {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "minSize"), fi.ValueOf(g.Spec.MinSize), "controlPlane InstanceGroup must have minSize set to 1"))
		}
		if fi.ValueOf(g.Spec.MaxSize) > 1 {
			allErrs = append(allErrs, field.Invalid(field.NewPath("spec", "maxSize"), fi.ValueOf(g.Spec.MaxSize), "controlPlane InstanceGroup must have maxSize set to 1, add more InstanceGroups instead"))
		}
	}

	return allErrs
}

// validateServices checks that each endpoint listed is one kOps knows about, and
// that the instance group has a role capable of serving it.
func validateServices(g *kops.InstanceGroup) field.ErrorList {
	allErrs := field.ErrorList{}
	if g.Spec.Services == nil {
		return allErrs
	}

	basePath := field.NewPath("spec", "services")
	if !featureflag.ExperimentalRoles.Enabled() {
		allErrs = append(allErrs, field.Forbidden(basePath,
			"spec.services requires the ExperimentalRoles feature flag"))
		return allErrs
	}

	var supported []string
	for _, service := range kops.AllWellKnownServices {
		supported = append(supported, string(service))
	}

	seen := map[kops.WellKnownService]bool{}
	for i, service := range g.Spec.Services {
		path := basePath.Index(i)

		if !slices.Contains(kops.AllWellKnownServices, service) {
			allErrs = append(allErrs, field.NotSupported(path, service, supported))
			continue
		}
		if seen[service] {
			allErrs = append(allErrs, field.Duplicate(path, service))
			continue
		}
		seen[service] = true

		switch service {
		case kops.WellKnownServiceKubeAPIServerExternal, kops.WellKnownServiceKubeAPIServerInternal:
			if !g.RunsAPIServer() {
				allErrs = append(allErrs, field.Forbidden(path,
					"only an InstanceGroup running the API server can serve this endpoint"))
			}
		case kops.WellKnownServiceEtcdMain:
			if !g.RunsEtcd() {
				allErrs = append(allErrs, field.Forbidden(path,
					"only an InstanceGroup running etcd can serve this endpoint"))
			}
		case kops.WellKnownServiceKopsController:
			if !g.IsControlPlaneType() {
				allErrs = append(allErrs, field.Forbidden(path,
					"only a control-plane InstanceGroup can serve this endpoint"))
			}
		}
	}

	return allErrs
}

// validateComponents checks that each component listed is one kOps knows about and that
// the instance group is one it can be placed on.
func validateComponents(g *kops.InstanceGroup) field.ErrorList {
	allErrs := field.ErrorList{}
	if g.Spec.Components == nil {
		return allErrs
	}

	basePath := field.NewPath("spec", "components")
	if !featureflag.ExperimentalRoles.Enabled() {
		allErrs = append(allErrs, field.Forbidden(basePath,
			"spec.components requires the ExperimentalRoles feature flag"))
		return allErrs
	}

	var supported []string
	for _, component := range kops.AllClusterComponents {
		supported = append(supported, string(component))
	}

	seen := map[kops.ClusterComponent]bool{}
	for i, component := range g.Spec.Components {
		path := basePath.Index(i)

		if !slices.Contains(kops.AllClusterComponents, component) {
			allErrs = append(allErrs, field.NotSupported(path, component, supported))
			continue
		}
		if seen[component] {
			allErrs = append(allErrs, field.Duplicate(path, component))
			continue
		}
		seen[component] = true
	}

	// These components need a kubeconfig signed by the cluster CA and have to come up before
	// the cluster is ready, which is only true on control-plane instances.
	if len(g.Spec.Components) > 0 && !g.IsControlPlaneType() {
		allErrs = append(allErrs, field.Forbidden(basePath,
			"cluster components can only be hosted on a control-plane InstanceGroup"))
	} else if len(g.Spec.Components) > 0 {
		role := g.Spec.Role
		switch {
		case !g.RunsAPIServer():
			// cloud-controller-manager and kops-controller talk to the API server on
			// localhost, and kops-controller's serving certificate is only issued to
			// instances running an API server.
			allErrs = append(allErrs, field.Forbidden(basePath,
				"cluster components can only be hosted on an InstanceGroup that runs an API server"))
		case !role.HasControlPlane() && (role.HasEtcd() || role.HasScheduler() || role.HasKubeControllerManager()):
			// Each of these roles adds a NoSchedule taint that not every hosted component
			// tolerates (kops-controller, for one, does not), so it would never be scheduled.
			allErrs = append(allErrs, field.Forbidden(basePath,
				"cluster components cannot be hosted on an InstanceGroup that also has the Etcd, Scheduler or KubeControllerManager role"))
		}
	}

	return allErrs
}
