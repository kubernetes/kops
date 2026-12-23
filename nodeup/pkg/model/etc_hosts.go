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

package model

import (
	"path"

	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
)

// EtcHostsBuilder seeds some hostnames into /etc/hosts, avoiding some circular dependencies.
type EtcHostsBuilder struct {
	*NodeupModelContext
}

var _ fi.NodeupModelBuilder = &EtcHostsBuilder{}

// Build is responsible for configuring the /etc/hosts tasks.
func (b *EtcHostsBuilder) Build(c *fi.NodeupModelBuilderContext) error {

	task := &nodetasks.UpdateEtcHostsTask{
		Name: "control-plane-address",
	}

	if b.HasAPIServer && !b.PublishesDNSRecords() {
		task.Records = append(task.Records, nodetasks.HostRecord{
			Hostname:  b.APIInternalName(),
			Addresses: []string{"127.0.0.1"},
		})
		if b.NodeupConfig.APIServerConfig != nil && b.NodeupConfig.APIServerConfig.API.PublicName != "" {
			task.Records = append(task.Records, nodetasks.HostRecord{
				Hostname:  b.NodeupConfig.APIServerConfig.API.PublicName,
				Addresses: []string{"127.0.0.1"},
			})
		}
	} else if len(b.BootConfig.APIServerIPs) > 0 {
		task.Records = append(task.Records, nodetasks.HostRecord{
			Hostname:  b.APIInternalName(),
			Addresses: b.BootConfig.APIServerIPs,
		})
		task.Records = append(task.Records, nodetasks.HostRecord{
			Hostname:  "kops-controller.internal." + b.NodeupConfig.ClusterName,
			Addresses: b.BootConfig.APIServerIPs,
		})
	}

	if b.HasAPIServer && !b.IsMaster {
		// APIServer only, no Etcd, need to point to the Etcd load balancer for every etcd cluster.
		etcdNames := b.NodeupConfig.EtcdClusterNames
		if len(etcdNames) == 0 {
			etcdNames = []string{"main", "events"}
		}
		for _, etcdClusterName := range etcdNames {
			task.Records = append(task.Records, nodetasks.HostRecord{
				Hostname:  etcdClusterName + ".etcd.internal." + b.NodeupConfig.ClusterName,
				Addresses: b.BootConfig.EtcdIPs,
			})
		}
	}

	// With the APIServerNodes feature, etcd-manager advertises <name>.etcd.internal.<cluster> as
	// the etcd client URL and uses it to list members once the cluster leaves quarantine.
	// Normally dns-controller publishes that name; without DNS nothing does, so etcd-manager's
	// reconcile loop sees zero members and stops (no backups, no membership changes). Point the
	// name at the local etcd for every cluster this instance is a member of. etcd listens for
	// clients on all interfaces and TLS is verified against the name, so loopback works.
	// In a multi-member etcd cluster this reaches only the local member, so etcd-manager sees
	// every member as healthy while the local etcd answers and no members while it does not.
	// The kube-apiserver on these instances already connects to etcd via 127.0.0.1.
	// On an instance with both the APIServer and Etcd roles these records replace the etcd load
	// balancer records added above, because later records for the same hostname win.
	if !b.PublishesDNSRecords() {
		for _, etcdClusterName := range b.localEtcdClusterNames() {
			task.Records = append(task.Records, nodetasks.HostRecord{
				Hostname:  etcdClusterName + ".etcd.internal." + b.NodeupConfig.ClusterName,
				Addresses: []string{"127.0.0.1"},
			})
		}
	}

	if len(task.Records) != 0 {
		c.AddTask(task)
	}

	return nil
}

// localEtcdClusterNames returns the names of the etcd clusters with a member on this instance.
// EtcdManifests holds only the manifests of this instance's instance group, one per etcd cluster
// it is a member of, named <cluster>-<instance group>.yaml. The whole file name is compared
// because etcd cluster names may themselves contain "-" (for example "main" and "main-b").
func (b *EtcHostsBuilder) localEtcdClusterNames() []string {
	var names []string
	for _, etcdClusterName := range b.NodeupConfig.EtcdClusterNames {
		manifestName := etcdClusterName + "-" + b.BootConfig.InstanceGroupName + ".yaml"
		for _, manifest := range b.NodeupConfig.EtcdManifests {
			if path.Base(manifest) == manifestName {
				names = append(names, etcdClusterName)
				break
			}
		}
	}
	return names
}
