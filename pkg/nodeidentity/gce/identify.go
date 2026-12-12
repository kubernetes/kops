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
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/compute/metadata"
	"golang.org/x/sync/singleflight"
	compute "google.golang.org/api/compute/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/nodeidentity"
	"k8s.io/kops/pkg/nodeidentity/clusterapi"
	"k8s.io/kops/pkg/nodeidentity/clusterapi/capimanager"
	"k8s.io/kops/pkg/nodelabels"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
)

// MetadataKeyInstanceGroupName is the key for the metadata that specifies the instance group name
// This is used by the gce nodeidentifier to securely identify the node instancegroup
const MetadataKeyInstanceGroupName = "kops-k8s-io-instance-group-name"

// LabelKeyCAPIRoleName is the label key used by the Cluster API Provider GCP to indicate the role of the instance.
const LabelKeyCAPIRoleName = "capg-role"

const (
	defaultCacheTTL        = 5 * time.Minute
	defaultMaxCacheEntries = 10000
)

type cacheEntry struct {
	info      *nodeidentity.Info
	expiresAt time.Time
}

// nodeIdentifier identifies a node from GCE
type nodeIdentifier struct {
	// computeService is the GCE client
	computeService *compute.Service

	// project is our GCE project; we require that instances be in this project
	project string

	// clusterName is the metadata.name of our cluster
	clusterName string

	// capiManager contains our CAPI support, if CAPI support is enabled
	capiManager *capimanager.Manager

	cacheMu         sync.Mutex
	cache           map[string]cacheEntry
	cacheTTL        time.Duration
	maxCacheEntries int

	sf singleflight.Group
}

// New creates and returns a nodeidentity.Identifier for Nodes running on GCE
func New(clusterName string, capiManager *capimanager.Manager) (nodeidentity.Identifier, error) {
	ctx := context.Background()

	computeService, err := compute.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("error building compute API client: %v", err)
	}

	// Project ID
	project := os.Getenv("GCP_PROJECT")
	if project != "" {
		klog.Infof("using project=%q from GCP_PROJECT env var", project)
	} else {
		project, err = metadata.ProjectID()
		if err != nil {
			return nil, fmt.Errorf("error reading project from GCE: %v", err)
		}
		project = strings.TrimSpace(project)
		if project == "" {
			return nil, fmt.Errorf("project metadata was empty")
		}
		klog.Infof("Found project=%q", project)
	}

	return &nodeIdentifier{
		computeService:  computeService,
		project:         project,
		clusterName:     clusterName,
		capiManager:     capiManager,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        defaultCacheTTL,
		maxCacheEntries: defaultMaxCacheEntries,
	}, nil
}

func cloneInfo(info *nodeidentity.Info) *nodeidentity.Info {
	if info == nil {
		return nil
	}
	return &nodeidentity.Info{
		InstanceID: info.InstanceID,
		Labels:     maps.Clone(info.Labels),
	}
}

func (i *nodeIdentifier) getCached(providerID string) (*nodeidentity.Info, bool) {
	now := time.Now()
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	entry, ok := i.cache[providerID]
	if !ok {
		return nil, false
	}
	if now.After(entry.expiresAt) {
		delete(i.cache, providerID)
		return nil, false
	}
	return cloneInfo(entry.info), true
}

func (i *nodeIdentifier) putCached(providerID string, info *nodeidentity.Info) {
	ttl := i.cacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	limit := i.maxCacheEntries
	if limit <= 0 {
		limit = defaultMaxCacheEntries
	}
	now := time.Now()
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	if i.cache == nil {
		i.cache = make(map[string]cacheEntry)
	}
	if _, exists := i.cache[providerID]; !exists && len(i.cache) >= limit {
		for k, v := range i.cache {
			if now.After(v.expiresAt) {
				delete(i.cache, k)
			}
		}
		if len(i.cache) >= limit {
			clear(i.cache)
		}
	}
	i.cache[providerID] = cacheEntry{
		info:      cloneInfo(info),
		expiresAt: now.Add(ttl),
	}
}

// IdentifyNode queries GCE for the node identity information
func (i *nodeIdentifier) IdentifyNode(ctx context.Context, node *corev1.Node) (*nodeidentity.Info, error) {
	providerID := node.Spec.ProviderID
	if providerID == "" {
		return nil, fmt.Errorf("providerID was not set for node %s", node.Name)
	}
	if !strings.HasPrefix(providerID, "gce://") {
		return nil, fmt.Errorf("providerID %q not recognized for node %s", providerID, node.Name)
	}

	tokens := strings.Split(strings.TrimPrefix(providerID, "gce://"), "/")
	if len(tokens) != 3 {
		return nil, fmt.Errorf("providerID %q not recognized for node %s", providerID, node.Name)
	}

	project := tokens[0]
	zone := tokens[1]
	instanceName := tokens[2]

	if project != i.project {
		return nil, fmt.Errorf("providerID %q did not match our project %q", providerID, i.project)
	}

	if info, ok := i.getCached(providerID); ok {
		return info, nil
	}

	val, err, _ := i.sf.Do(providerID, func() (any, error) {
		if info, ok := i.getCached(providerID); ok {
			return info, nil
		}

		instance, err := i.getInstance(ctx, zone, instanceName)
		if err != nil {
			return nil, err
		}

		instanceStatus := instance.Status
		if instanceStatus != "RUNNING" {
			return nil, fmt.Errorf("found instance %q, but status is %q", instanceName, instanceStatus)
		}

		capgRole := instance.Labels[LabelKeyCAPIRoleName]

		var capiMachine *clusterapi.Machine

		if i.capiManager != nil && capgRole != "" {
			capiCluster := types.NamespacedName{
				Namespace: metav1.NamespaceSystem,
				Name:      gce.SafeClusterName(i.clusterName),
			}
			m, err := i.capiManager.FindMachineByProviderID(ctx, providerID, capiCluster)
			if err != nil {
				return nil, fmt.Errorf("error finding Machine with providerID %q: %w", providerID, err)
			}
			capiMachine = m
		}

		var igName string
		if capiMachine == nil {
			instanceTemplate, err := gce.GetInstanceTemplateForMIGMember(ctx, i.computeService, i.project, instance)
			if err != nil {
				return nil, err
			}

			igName = gce.GetMetadataValue(instanceTemplate.Properties.Metadata, MetadataKeyInstanceGroupName)
			if igName == "" {
				return nil, fmt.Errorf("ig name not set on instance template %s", instanceTemplate.Name)
			}
		}

		info := &nodeidentity.Info{}
		// info.InstanceID TODO: InstanceID is only used by the provider?

		var tags []string
		if instance.Tags != nil {
			tags = instance.Tags.Items
		}
		labels := nodeLabelsForTags(i.clusterName, tags, instance.SelfLink)
		if igName != "" {
			labels[kops.NodeLabelInstanceGroup] = igName
		}
		info.Labels = labels

		i.putCached(providerID, info)
		return info, nil
	})
	if err != nil {
		return nil, err
	}

	return cloneInfo(val.(*nodeidentity.Info)), nil
}

// nodeLabelsForTags maps an instance's network tags to the node role labels kops-controller
// should apply.
//
// kOps puts one tag on the instance per role of its instance group, so an instance group carrying
// several roles, such as a kube-scheduler alongside the API server it talks to, gets the label for
// each of them.
func nodeLabelsForTags(clusterName string, tags []string, selfLink string) map[string]string {
	tagToRole := make(map[string]kops.InstanceGroupRole)
	for _, role := range kops.AllInstanceGroupRoles {
		tagToRole[gce.TagForRole(clusterName, role)] = role
	}

	labels := make(map[string]string)
	for _, tag := range tags {
		role, found := tagToRole[tag]
		if !found {
			continue
		}
		switch role {
		case kops.InstanceGroupRoleControlPlane:
			labels[nodelabels.RoleLabelControlPlane20] = ""
		case kops.InstanceGroupRoleNode:
			labels[nodelabels.RoleLabelNode16] = ""
		case kops.InstanceGroupRoleAPIServer:
			labels[nodelabels.RoleLabelAPIServer16] = ""
		case kops.InstanceGroupRoleEtcd:
			labels[nodelabels.RoleLabelEtcd] = ""
		case kops.InstanceGroupRoleScheduler:
			labels[nodelabels.RoleLabelScheduler] = ""
		case kops.InstanceGroupRoleKubeControllerManager:
			labels[nodelabels.RoleLabelKubeControllerManager] = ""
		case kops.InstanceGroupRoleBastion:
			// Bastions are not cluster members, so they have no node label.
		default:
			klog.Warningf("unknown node role %q for server %q", role, selfLink)
		}
	}
	return labels
}

// getInstance queries GCE for the instance with the specified name, returning an error if not found
func (i *nodeIdentifier) getInstance(ctx context.Context, zone string, instanceName string) (*compute.Instance, error) {
	instance, err := i.computeService.Instances.Get(i.project, zone, instanceName).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("error fetching GCE instance: %w", err)
	}

	return instance, nil
}
