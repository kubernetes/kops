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

package aws

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"

	"k8s.io/kops/pkg/nodeidentity"
	"k8s.io/kops/util/pkg/awslog"
)

const (
	// CloudTagInstanceGroupName is a cloud tag that defines the instance group name
	// This is used by the aws nodeidentifier to securely identify the node instancegroup
	CloudTagInstanceGroupName = "kops.k8s.io/instancegroup"
	// ClusterAutoscalerNodeTemplateLabel is the prefix used on node labels when copying to cloud tags.
	ClusterAutoscalerNodeTemplateLabel = "k8s.io/cluster-autoscaler/node-template/label/"
	// The expiration time of nodeidentity.Info cache.
	cacheTTL           = 60 * time.Minute
	maxCacheEntries    = 10000
	KarpenterNodeLabel = "karpenter.sh/"
)

type cacheEntry struct {
	info      *nodeidentity.Info
	expiresAt time.Time
}

// nodeIdentifier identifies a node from EC2
type nodeIdentifier struct {
	// client is the ec2 interface
	ec2Client ec2.DescribeInstancesAPIClient

	// cacheMu protects cache.
	cacheMu sync.Mutex
	// cache is a bounded TTL cache of nodeidentity.Info keyed by instanceID.
	cache map[string]cacheEntry
	// cacheTTL is the expiration duration for cached entries; defaults to cacheTTL.
	cacheTTL time.Duration
	// maxCacheEntries caps cache size; defaults to maxCacheEntries.
	maxCacheEntries int
	// cacheEnabled indicates if caching should be used
	cacheEnabled bool

	// sf coalesces concurrent EC2 DescribeInstances lookups for the same instanceID.
	sf singleflight.Group
}

// New creates and returns a nodeidentity.Identifier for Nodes running on AWS
func New(ctx context.Context, cacheNodeidentityInfo bool) (nodeidentity.Identifier, error) {
	config, err := awsconfig.LoadDefaultConfig(ctx, awslog.WithAWSLogger())
	if err != nil {
		return nil, fmt.Errorf("error loading AWS config: %v", err)
	}

	imdsClient := imds.NewFromConfig(config)

	regionResp, err := imdsClient.GetRegion(ctx, &imds.GetRegionInput{})
	if err != nil {
		return nil, fmt.Errorf("error querying ec2 metadata service (for region): %v", err)
	}

	config.Region = regionResp.Region
	ec2Client := ec2.NewFromConfig(config)

	return &nodeIdentifier{
		ec2Client:       ec2Client,
		cache:           make(map[string]cacheEntry),
		cacheTTL:        cacheTTL,
		maxCacheEntries: maxCacheEntries,
		cacheEnabled:    cacheNodeidentityInfo,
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

func (i *nodeIdentifier) getCached(instanceID string) (*nodeidentity.Info, bool) {
	if !i.cacheEnabled {
		return nil, false
	}
	now := time.Now()
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	entry, ok := i.cache[instanceID]
	if !ok {
		return nil, false
	}
	if now.After(entry.expiresAt) {
		delete(i.cache, instanceID)
		return nil, false
	}
	return cloneInfo(entry.info), true
}

func (i *nodeIdentifier) putCached(instanceID string, info *nodeidentity.Info) {
	if !i.cacheEnabled {
		return
	}
	ttl := i.cacheTTL
	if ttl <= 0 {
		ttl = cacheTTL
	}
	limit := i.maxCacheEntries
	if limit <= 0 {
		limit = maxCacheEntries
	}
	now := time.Now()
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	if i.cache == nil {
		i.cache = make(map[string]cacheEntry)
	}
	if _, exists := i.cache[instanceID]; !exists && len(i.cache) >= limit {
		for k, v := range i.cache {
			if now.After(v.expiresAt) {
				delete(i.cache, k)
			}
		}
		if len(i.cache) >= limit {
			clear(i.cache)
		}
	}
	i.cache[instanceID] = cacheEntry{
		info:      cloneInfo(info),
		expiresAt: now.Add(ttl),
	}
}

// IdentifyNode queries AWS for the node identity information
func (i *nodeIdentifier) IdentifyNode(ctx context.Context, node *corev1.Node) (*nodeidentity.Info, error) {
	providerID := node.Spec.ProviderID
	if providerID == "" {
		return nil, fmt.Errorf("providerID was not set for node %s", node.Name)
	}
	if !strings.HasPrefix(providerID, "aws://") {
		return nil, fmt.Errorf("providerID %q not recognized for node %s", providerID, node.Name)
	}

	tokens := strings.Split(strings.TrimPrefix(providerID, "aws://"), "/")
	if len(tokens) != 3 || tokens[2] == "" {
		return nil, fmt.Errorf("providerID %q not recognized for node %s", providerID, node.Name)
	}

	// zone := tokens[1]
	instanceID := tokens[2]

	// If caching is enabled try pulling nodeidentity.Info from cache before
	// doing a EC2 API call.
	if info, ok := i.getCached(instanceID); ok {
		return info, nil
	}

	val, err, _ := i.sf.Do(instanceID, func() (any, error) {
		if info, ok := i.getCached(instanceID); ok {
			return info, nil
		}

		// Based on node-authorizer code
		instance, err := i.getInstance(ctx, instanceID)
		if err != nil {
			return nil, err
		}

		var instanceState ec2types.InstanceStateName
		if instance.State != nil {
			instanceState = instance.State.Name
		}
		if instanceState != ec2types.InstanceStateNameRunning && instanceState != ec2types.InstanceStateNamePending {
			return nil, fmt.Errorf("found instance %q, but state is %q", instanceID, instanceState)
		}

		labels := map[string]string{}
		if len(instance.InstanceLifecycle) > 0 {
			labels[fmt.Sprintf("node-role.kubernetes.io/%s-worker", instance.InstanceLifecycle)] = "true"
		}

		info := &nodeidentity.Info{
			InstanceID: instanceID,
			Labels:     labels,
		}

		for _, tag := range instance.Tags {
			key := aws.ToString(tag.Key)
			if strings.HasPrefix(key, ClusterAutoscalerNodeTemplateLabel) {
				info.Labels[strings.TrimPrefix(aws.ToString(tag.Key), ClusterAutoscalerNodeTemplateLabel)] = aws.ToString(tag.Value)
			}
		}

		i.putCached(instanceID, info)
		return info, nil
	})
	if err != nil {
		return nil, err
	}

	return cloneInfo(val.(*nodeidentity.Info)), nil
}

// getInstance queries EC2 for the instance with the specified ID, returning an error if not found
func (i *nodeIdentifier) getInstance(ctx context.Context, instanceID string) (*ec2types.Instance, error) {
	// Based on node-authorizer code
	resp, err := i.ec2Client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		InstanceIds: []string{instanceID},
	})
	if err != nil {
		return nil, fmt.Errorf("error from ec2 DescribeInstances request: %v", err)
	}

	// check we found some instances
	if len(resp.Reservations) == 0 || len(resp.Reservations[0].Instances) == 0 {
		return nil, fmt.Errorf("missing instance id: %s", instanceID)
	}
	if len(resp.Reservations[0].Instances) > 1 {
		return nil, fmt.Errorf("found multiple instances with instance id: %s", instanceID)
	}

	instance := resp.Reservations[0].Instances[0]
	return &instance, nil
}
