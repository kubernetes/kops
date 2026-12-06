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

package gce

import (
	"errors"
	"fmt"
	"strings"

	"google.golang.org/api/googleapi"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/truncate"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce/gcenames"
)

func IsNotFound(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}

	// We could also check for Errors[].Resource == "notFound"

	return apiErr.Code == 404
}

func IsNotReady(err error) bool {
	apiErr, ok := err.(*googleapi.Error)
	if !ok {
		return false
	}
	for _, e := range apiErr.Errors {
		if e.Reason == "resourceNotReady" {
			return true
		}
	}
	return false
}

// ClusterPrefixedName returns a cluster-prefixed name, with a maxLength
func ClusterPrefixedName(objectName string, clusterName string, maxLength int) string {
	return gcenames.ClusterPrefixedName(objectName, clusterName, maxLength)
}

// ClusterSuffixedName returns a cluster-suffixed name, with a maxLength
func ClusterSuffixedName(objectName string, clusterName string, maxLength int) string {
	prefix := objectName + "-"
	suffixLength := maxLength - len(prefix)
	if suffixLength < 10 {
		klog.Fatalf("cannot construct a reasonable object name of length %d with a prefix of length %d (%q)", maxLength, len(prefix), prefix)
	}

	// GCE does not support . in tags / names
	safeClusterName := strings.ReplaceAll(clusterName, ".", "-")

	opt := truncate.TruncateStringOptions{
		MaxLength:     suffixLength,
		AlwaysAddHash: false,
		HashLength:    6,
	}
	suffix := truncate.TruncateString(safeClusterName, opt)

	return prefix + suffix
}

// SafeClusterName returns a safe cluster name
// Deprecated: prefer ClusterSuffixedName
func SafeClusterName(clusterName string) string {
	return gcenames.SafeClusterName(clusterName)
}

type Label struct {
	Key   string
	Value string
}

// LabelForCluster returns the GCE label we use for resources for this cluster.
func LabelForCluster(clusterName string) Label {
	v := SafeClusterName(clusterName)
	return Label{Key: gceLabelNameKubernetesCluster, Value: v}
}

// SafeTruncatedClusterName returns a safe and truncated cluster name
func SafeTruncatedClusterName(clusterName string, maxLength int) string {
	// GCE does not support . in tags / names
	safeClusterName := strings.ReplaceAll(clusterName, ".", "-")

	opt := truncate.TruncateStringOptions{
		MaxLength:     maxLength,
		AlwaysAddHash: false,
		HashLength:    6,
	}
	truncatedClusterName := truncate.TruncateString(safeClusterName, opt)

	return truncatedClusterName
}

// SafeObjectName returns the object name and cluster name escaped for GCE
func SafeObjectName(name string, clusterName string) string {
	gceName := name + "-" + clusterName

	// TODO: If the cluster name > some max size (32?) we should curtail it
	return SafeClusterName(gceName)
}

// ServiceAccountName returns the cluster-suffixed service-account name
func ServiceAccountName(name string, clusterName string) string {
	return ClusterSuffixedName(name, clusterName, 30)
}

// LastComponent returns the last component of a URL, i.e. anything after the last slash
// If there is no slash, returns the whole string
func LastComponent(s string) string {
	lastSlash := strings.LastIndex(s, "/")
	if lastSlash != -1 {
		s = s[lastSlash+1:]
	}
	return s
}

// SSHUsernameForImage returns the username under which SSH public keys are registered in the
// instance's "ssh-keys" metadata; the GCE guest agent creates this user on first boot. kOps
// historically used fi.SecretNameSSHPrimary ("admin"), but on Ubuntu images the guest agent fails
// to create that user because those images ship with an "admin" group
// (https://github.com/kubernetes/kops/issues/16175), so the key was never installed. For Ubuntu
// images we use the image's built-in "ubuntu" user instead. Other images keep "admin" so that SSH
// access to existing non-Ubuntu clusters is unchanged.
func SSHUsernameForImage(image string) string {
	name := LastComponent(image)
	if strings.HasPrefix(strings.ToLower(name), "ubuntu") {
		return "ubuntu"
	}
	return fi.SecretNameSSHPrimary
}

// UseStartupScript reports whether a GCE instance template should pass the nodeup bootstrap
// script via the "startup-script" metadata key instead of "user-data".
//
// GCE guarantees "startup-script" (via Google Guest Agent) across all official Linux images,
// whereas "user-data" (cloud-init) is only pre-installed on some distros (such as Ubuntu and
// COS). However, additionalUserData wraps scripts in a cloud-init MIME multipart document that
// only works with "user-data". When gce.UseStartupScript is non-nil, the explicit setting
// always wins; otherwise kOps defaults to "startup-script" unless additionalUserData is set.
func UseStartupScript(gce *kops.GCESpec, ig *kops.InstanceGroup) bool {
	if gce != nil && gce.UseStartupScript != nil {
		return *gce.UseStartupScript
	}
	if ig != nil && len(ig.Spec.AdditionalUserData) > 0 {
		return false
	}
	return true
}

// ZoneToRegion maps a GCE zone name to a GCE region name, returning an error if it cannot be mapped
func ZoneToRegion(zone string) (string, error) {
	tokens := strings.Split(zone, "-")
	if len(tokens) <= 2 {
		return "", fmt.Errorf("invalid GCE Zone: %v", zone)
	}
	region := tokens[0] + "-" + tokens[1]
	return region, nil
}
