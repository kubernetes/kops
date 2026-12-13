/*
Copyright 2020 The Kubernetes Authors.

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

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	"k8s.io/kops/pkg/apis/kops"
	kopsvalidation "k8s.io/kops/pkg/apis/kops/validation"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/bootstrap"
	"k8s.io/kops/pkg/commands"
	"k8s.io/kops/pkg/nodeidentity/clusterapi"
)

const (
	defaultVFSCacheTTL     = 30 * time.Second
	defaultVFSCacheMaxSize = 512
)

type cachedBytes struct {
	data      []byte
	expiresAt time.Time
}

// bytesTTLCache coalesces concurrent VFS reads with singleflight and caches results briefly
// so fleet-wide bootstrap bursts do not amplify into thousands of S3/GCS calls.
type bytesTTLCache struct {
	name     string
	ttl      time.Duration
	maxItems int

	mu      sync.RWMutex
	entries map[string]cachedBytes
	sf      singleflight.Group
}

func newBytesTTLCache(name string, ttl time.Duration, maxItems int) *bytesTTLCache {
	if ttl <= 0 {
		ttl = defaultVFSCacheTTL
	}
	if maxItems <= 0 {
		maxItems = defaultVFSCacheMaxSize
	}
	return &bytesTTLCache{
		name:     name,
		ttl:      ttl,
		maxItems: maxItems,
		entries:  make(map[string]cachedBytes),
	}
}

func (c *bytesTTLCache) GetOrLoad(ctx context.Context, key string, loader func(context.Context) ([]byte, error)) ([]byte, error) {
	now := time.Now()
	c.mu.RLock()
	if entry, ok := c.entries[key]; ok && now.Before(entry.expiresAt) {
		c.mu.RUnlock()
		metrics.CacheLookupsTotal.WithLabelValues(c.name, "hit").Inc()
		if entry.data == nil {
			return nil, nil
		}
		out := make([]byte, len(entry.data))
		copy(out, entry.data)
		return out, nil
	}
	c.mu.RUnlock()
	metrics.CacheLookupsTotal.WithLabelValues(c.name, "miss").Inc()

	ch := c.sf.DoChan(key, func() (any, error) {
		// Re-check inside singleflight in case another caller just populated the cache.
		nowInner := time.Now()
		c.mu.RLock()
		if entry, ok := c.entries[key]; ok && nowInner.Before(entry.expiresAt) {
			c.mu.RUnlock()
			return entry.data, nil
		}
		c.mu.RUnlock()

		// Use a detached timeout so one canceled caller does not abort coalesced waiters.
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()

		data, err := loader(loadCtx)
		if err != nil {
			return nil, err
		}

		var stored []byte
		if data != nil {
			stored = make([]byte, len(data))
			copy(stored, data)
		}

		c.mu.Lock()
		if len(c.entries) >= c.maxItems {
			for k, v := range c.entries {
				if nowInner.After(v.expiresAt) {
					delete(c.entries, k)
				}
			}
			if len(c.entries) >= c.maxItems {
				clear(c.entries)
			}
		}
		c.entries[key] = cachedBytes{
			data:      stored,
			expiresAt: time.Now().Add(c.ttl),
		}
		c.mu.Unlock()

		return stored, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		data, _ := res.Val.([]byte)
		if data == nil {
			return nil, nil
		}
		out := make([]byte, len(data))
		copy(out, data)
		return out, nil
	}
}

func (s *Server) getNodeConfig(ctx context.Context, req *nodeup.BootstrapRequest, identity *bootstrap.VerifyResult) (*nodeup.NodeConfig, error) {
	log := klog.FromContext(ctx)

	if identity == nil {
		return nil, fmt.Errorf("node identity is required")
	}

	// Never log req directly: it carries Challenge.ChallengeSecret.
	log.V(2).Info("getting node config",
		"nodeName", identity.NodeName,
		"instanceGroup", identity.InstanceGroupName,
		"includeNodeConfig", req.IncludeNodeConfig,
		"certsRequested", len(req.Certs),
	)

	instanceGroupName := identity.InstanceGroupName
	if instanceGroupName == "" {
		if identity.CAPIMachine == nil {
			return nil, fmt.Errorf("did not find owner for node %q", identity.NodeName)
		}
		// CAPI path: the InstanceGroup is synthesized from the Machine and
		// the name never reaches the configBase path, so we don't validate it.
	} else if errs := kopsvalidation.ValidateInstanceGroupName(instanceGroupName, field.NewPath("instanceGroupName")); len(errs) > 0 {
		return nil, fmt.Errorf("invalid InstanceGroup name: %v", errs.ToAggregate())
	}

	var nodeConfig *nodeup.NodeConfig

	configBuilder := &commands.ConfigBuilder{
		Clientset:   s.clientset,
		ClusterName: s.opt.ClusterName,
	}

	if identity.CAPIMachine != nil && instanceGroupName == "" {
		// We have a CAPI Machine (but no instance group)
		instanceGroup, err := s.buildInstanceGroupFromCAPI(ctx, identity.CAPIMachine)
		if err != nil {
			return nil, fmt.Errorf("error building InstanceGroup from CAPI Machine: %w", err)
		}
		log.V(2).Info("built InstanceGroup from CAPI Machine", "instanceGroup", instanceGroup.Name)
		configBuilder.InstanceGroup = instanceGroup
	} else if s.opt.Cloud == "metal" {
		configBuilder.InstanceGroupName = instanceGroupName
	} else {
		p := s.configBase.Join("igconfig", "node", instanceGroupName, "nodeupconfig.yaml")

		b, err := s.nodeConfigCache.GetOrLoad(ctx, instanceGroupName, func(loadCtx context.Context) ([]byte, error) {
			return p.ReadFile(loadCtx)
		})
		if err != nil {
			return nil, fmt.Errorf("error loading NodeupConfig %q: %w", p, err)
		}
		nodeConfig = &nodeup.NodeConfig{}
		nodeConfig.NodeupConfig = string(b)
	}

	if nodeConfig == nil {
		bootstrapData, err := configBuilder.GetBootstrapData(ctx)
		if err != nil {
			return nil, fmt.Errorf("building nodeConfig for instanceGroup: %w", err)
		}
		nodeupConfig, err := json.Marshal(bootstrapData.NodeupConfig)
		if err != nil {
			return nil, fmt.Errorf("marshalling nodeupConfig: %w", err)
		}
		nodeConfig = &nodeup.NodeConfig{}
		nodeConfig.NodeupConfig = string(nodeupConfig)
	}

	{
		secretIDs := []string{
			"dockerconfig",
		}
		nodeConfig.NodeSecrets = make(map[string][]byte)
		for _, id := range secretIDs {
			secretData, err := s.secretCache.GetOrLoad(ctx, id, func(_ context.Context) ([]byte, error) {
				secret, err := s.secretStore.FindSecret(id)
				if err != nil {
					return nil, err
				}
				if secret == nil {
					return nil, nil
				}
				return secret.Data, nil
			})
			if err != nil {
				return nil, fmt.Errorf("error loading secret %q: %w", id, err)
			}
			if secretData != nil {
				nodeConfig.NodeSecrets[id] = secretData
			}
		}
	}

	return nodeConfig, nil
}

// buildInstanceGroupFromCAPI builds an InstanceGroup from a CAPI Machine, for building bootstrap data.
// It builds a minimal instanceGroup, because many fields (e.g. image, machineType, minSize, maxSize)
// are not relevant for building the bootstrap data.
func (s *Server) buildInstanceGroupFromCAPI(ctx context.Context, capiMachine *clusterapi.Machine) (*kops.InstanceGroup, error) {
	log := klog.FromContext(ctx)

	capiDeploymentName := capiMachine.GetDeploymentName()
	if capiDeploymentName == "" {
		return nil, fmt.Errorf("CAPI Machine is missing cluster.x-k8s.io/deployment-name label")
	}
	failureDomain := capiMachine.GetFailureDomain()
	if failureDomain == "" {
		return nil, fmt.Errorf("CAPI Machine is missing spec.failureDomain")
	}

	ig := &kops.InstanceGroup{}
	ig.Labels = map[string]string{}
	ig.Name = capiDeploymentName
	ig.Spec.Zones = []string{failureDomain}
	ig.Spec.Role = "Node"
	// The machine image is chosen by the CAPI infrastructure provider and is not used for
	// nodeup config generation; the placeholder avoids resolving a default from the channel.
	ig.Spec.Image = "placeholder-image"

	log.V(2).Info("built InstanceGroup from CAPI Machine", "instanceGroup", ig.Name, "zone", failureDomain)
	return ig, nil
}
