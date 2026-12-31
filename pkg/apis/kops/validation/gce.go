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
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

var (
	gceValidNicTypes                  = []string{"GVNIC", "IDPF", "VIRTIO_NET"}
	gceValidTotalEgressBandwidthTiers = []string{"DEFAULT", "TIER_1"}
)

func gceValidateInstanceGroupSpec(ig *kops.InstanceGroup, fldPath *field.Path) field.ErrorList {
	if ig.Spec.GCE == nil {
		return nil
	}
	allErrs := field.ErrorList{}
	allErrs = append(allErrs, IsValidValue(fldPath.Child("nicType"), ig.Spec.GCE.NicType, gceValidNicTypes)...)
	allErrs = append(allErrs, IsValidValue(fldPath.Child("totalEgressBandwidthTier"), ig.Spec.GCE.TotalEgressBandwidthTier, gceValidTotalEgressBandwidthTiers)...)
	return allErrs
}

func gceValidateCluster(c *kops.Cluster) field.ErrorList {
	allErrs := field.ErrorList{}

	fieldSpec := field.NewPath("spec")

	for i, subnet := range c.Spec.Networking.Subnets {
		f := fieldSpec.Child("networking", "subnets").Index(i)
		if subnet.Zone != "" {
			allErrs = append(allErrs, field.Invalid(f.Child("zone"), subnet.Zone, "zones should not be specified for GCE subnets, as GCE subnets are regional"))
		}
	}

	return allErrs
}

func gceCrossValidateInstanceGroup(ig *kops.InstanceGroup, cluster *kops.Cluster) field.ErrorList {
	allErrs := field.ErrorList{}

	if len(ig.Spec.Subnets) > 1 {
		allErrs = append(allErrs, field.TooMany(field.NewPath("spec", "subnets"), len(ig.Spec.Subnets), 1))
		return allErrs
	}
	if len(ig.Spec.Subnets) == 0 {
		return allErrs
	}

	var primaryRegion, subnetRegion string
	for i := range cluster.Spec.Networking.Subnets {
		sn := &cluster.Spec.Networking.Subnets[i]
		if primaryRegion == "" && sn.Region != "" {
			primaryRegion = sn.Region
		}
		if sn.Name == ig.Spec.Subnets[0] {
			subnetRegion = sn.Region
		}
	}
	if subnetRegion == "" {
		return allErrs
	}

	if ig.Spec.Role.IsControlPlaneType() && primaryRegion != "" && subnetRegion != primaryRegion {
		allErrs = append(allErrs, field.Forbidden(
			field.NewPath("spec", "subnets").Index(0),
			fmt.Sprintf("control-plane instance groups must use a subnet in primary region %q, got %q", primaryRegion, subnetRegion),
		))
	}

	for i, zone := range ig.Spec.Zones {
		if !strings.HasPrefix(zone, subnetRegion+"-") {
			allErrs = append(allErrs, field.Invalid(
				field.NewPath("spec", "zones").Index(i),
				zone,
				fmt.Sprintf("zone must be in subnet %q region %q", ig.Spec.Subnets[0], subnetRegion),
			))
		}
	}

	return allErrs
}

func gceValidateInstanceGroup(ig *kops.InstanceGroup, cloud gce.GCECloud) field.ErrorList {
	allErrs := field.ErrorList{}

	if ig.Spec.GCPProvisioningModel != nil {
		fieldSpec := field.NewPath("spec")
		allErrs = append(allErrs, IsValidValue(fieldSpec.Child("gcpProvisioningModel"), ig.Spec.GCPProvisioningModel, []string{"STANDARD", "SPOT"})...)
	}

	if len(ig.Spec.Zones) == 0 {
		allErrs = append(allErrs, field.Required(field.NewPath("spec", "zones"), "zones should be specified"))
	}
	return allErrs
}
