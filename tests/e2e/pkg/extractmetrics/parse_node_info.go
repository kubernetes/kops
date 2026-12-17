/*
Copyright 2026 The Kubernetes Authors.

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

package extractmetrics

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/kops/pkg/dump"
	"sigs.k8s.io/yaml"
)

// toolboxDumpPartial decodes only the fields needed from toolbox-dump.yaml so we avoid
// coupling to every cloud provider's full resource schema.
type toolboxDumpPartial struct {
	Instances []struct {
		Name  string   `json:"name"`
		Roles []string `json:"roles"`
	} `json:"instances"`
	Resources []struct {
		// GCE compute#instance fields
		Kind               string `json:"kind"`
		Name               string `json:"name"`
		CreationTimestamp  string `json:"creationTimestamp"`
		LastStartTimestamp string `json:"lastStartTimestamp"`

		// AWS resource fields
		ID   string          `json:"id"`
		Type string          `json:"type"`
		Raw  json.RawMessage `json:"raw"`
	} `json:"resources"`
}

// parseCloudInstanceGroups extracts instance metadata and cloud creation timestamps from cloud-instance-groups.yaml.
func parseCloudInstanceGroups(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, dump.CloudInstanceGroupsFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var groups []dump.CloudInstanceGroupDump
	if err := yaml.Unmarshal(data, &groups); err != nil {
		return err
	}
	for _, g := range groups {
		for _, inst := range g.Instances {
			name := inst.Node
			if name == "" {
				name = instanceNameFromID(inst.ID)
			}
			if name == "" {
				continue
			}
			b := getOrCreate(name)
			if b.instanceGroup == "" {
				b.instanceGroup = g.InstanceGroup
			}
			if b.machineType == "" {
				b.machineType = inst.MachineType
			}
			if b.role == "" {
				b.role = normalizeRole(inst.Roles)
			}
			if !inst.CreationTimestamp.IsZero() {
				b.addEvent(EventInstanceCreated, inst.CreationTimestamp, dump.CloudInstanceGroupsFileName)
			}
		}
	}
	return nil
}

// parseToolboxDump extracts instance roles and cloud provider launch timestamps from toolbox-dump.yaml.
func parseToolboxDump(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "toolbox-dump.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var td toolboxDumpPartial
	if err := yaml.Unmarshal(data, &td); err != nil {
		return err
	}
	for _, inst := range td.Instances {
		if inst.Name == "" {
			continue
		}
		b := getOrCreate(inst.Name)
		if b.role == "" {
			b.role = normalizeRole(inst.Roles)
		}
	}
	for _, r := range td.Resources {
		if r.Kind == "compute#instance" && r.Name != "" {
			b := getOrCreate(r.Name)
			if ts, ok := parseRFC3339(r.CreationTimestamp); ok {
				b.addEventIfMissing(EventInstanceCreated, ts, "toolbox-dump.yaml")
			}
			if ts, ok := parseRFC3339(r.LastStartTimestamp); ok {
				b.addEventIfMissing(EventInstanceStarted, ts, "toolbox-dump.yaml")
			}
		} else if len(r.Raw) > 0 && r.Raw[0] == '{' && r.ID != "" {
			var rawInst struct {
				LaunchTime string `json:"LaunchTime"`
			}
			if err := json.Unmarshal(r.Raw, &rawInst); err == nil && rawInst.LaunchTime != "" {
				b := getOrCreate(r.ID)
				if ts, ok := parseRFC3339(rawInst.LaunchTime); ok {
					b.addEventIfMissing(EventInstanceCreated, ts, "toolbox-dump.yaml")
				}
			}
		}
	}
	return nil
}

// parseK8sNodes extracts node labels, registration times, and Ready/NetworkUnavailable transitions from cluster-info/nodes.yaml.
func parseK8sNodes(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "cluster-info", "nodes.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var nodeList corev1.NodeList
	if err := yaml.Unmarshal(data, &nodeList); err != nil {
		return err
	}
	for i := range nodeList.Items {
		n := &nodeList.Items[i]
		if n.Name == "" {
			continue
		}
		b := getOrCreate(n.Name)
		if ig := n.Labels["kops.k8s.io/instancegroup"]; ig != "" {
			b.instanceGroup = ig
		}
		if mt := n.Labels["node.kubernetes.io/instance-type"]; mt != "" {
			b.machineType = mt
		}
		if role := roleFromNodeLabels(n.Labels); role != "" {
			b.role = role
		}
		if !n.CreationTimestamp.IsZero() {
			b.addEvent(EventNodeRegistered, n.CreationTimestamp.Time, "cluster-info/nodes.yaml")
		}
		for _, address := range n.Status.Addresses {
			if address.Type == corev1.NodeExternalIP || address.Type == corev1.NodeInternalIP {
				b.addresses = append(b.addresses, address.Address)
			}
		}
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue && !cond.LastTransitionTime.IsZero() {
				b.ready = true
				b.addEvent(EventNodeReady, cond.LastTransitionTime.Time, "cluster-info/nodes.yaml")
			}
			if cond.Type == corev1.NodeNetworkUnavailable && cond.Status == corev1.ConditionFalse && !cond.LastTransitionTime.IsZero() {
				b.addEvent(EventNetworkReady, cond.LastTransitionTime.Time, "cluster-info/nodes.yaml")
			}
		}
	}
	return nil
}

// parseK8sNodeEvents extracts NodeReady and kubelet start milestones from cluster-info/default/events.yaml.
func parseK8sNodeEvents(artifactsDir string, getOrCreate func(string) *nodeBuilder) error {
	p := filepath.Join(artifactsDir, "cluster-info", "default", "events.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var eventList corev1.EventList
	if err := yaml.Unmarshal(data, &eventList); err != nil {
		return err
	}
	for i := range eventList.Items {
		ev := &eventList.Items[i]
		if ev.InvolvedObject.Kind != "Node" || ev.InvolvedObject.Name == "" {
			continue
		}
		ts := eventTimestamp(ev)
		if ts.IsZero() {
			continue
		}
		b := getOrCreate(ev.InvolvedObject.Name)
		switch ev.Reason {
		case "NodeReady":
			// Record all NodeReady events; duration calculation uses the earliest one
			// in case the node flapped Ready later during e2e.
			b.ready = true
			b.addEvent(EventNodeReady, ts, "cluster-info/default/events.yaml")
		case "Starting":
			if strings.Contains(ev.Message, "Starting kubelet") {
				b.addEventIfMissing(EventKubeletStarted, ts, "cluster-info/default/events.yaml")
			}
		}
	}
	return nil
}

// parseRFC3339 parses an RFC3339/RFC3339Nano timestamp string into UTC.
func parseRFC3339(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

// eventTimestamp returns the earliest populated timestamp field on a Kubernetes Event in UTC.
func eventTimestamp(ev *corev1.Event) time.Time {
	if !ev.FirstTimestamp.IsZero() {
		return ev.FirstTimestamp.Time.UTC()
	}
	if !ev.EventTime.IsZero() {
		return ev.EventTime.Time.UTC()
	}
	if !ev.LastTimestamp.IsZero() {
		return ev.LastTimestamp.Time.UTC()
	}
	return time.Time{}
}

// instanceNameFromID returns the trailing resource name from a cloud instance ID or URL.
func instanceNameFromID(id string) string {
	if id == "" {
		return ""
	}
	if strings.Contains(id, "/") {
		return path.Base(id)
	}
	return id
}

// normalizeRole maps cloud or kOps instance role names to canonical role labels ("control-plane", "bastion", or "node").
func normalizeRole(roles []string) string {
	for _, r := range roles {
		switch strings.ToLower(r) {
		case "control-plane", "master", "api-server", "apiserver":
			return "control-plane"
		case "bastion":
			return "bastion"
		}
	}
	if len(roles) > 0 {
		return "node"
	}
	return ""
}

// roleFromNodeLabels infers a canonical node role from Kubernetes node-role labels.
func roleFromNodeLabels(labels map[string]string) string {
	for _, k := range []string{
		"node-role.kubernetes.io/control-plane",
		"node-role.kubernetes.io/master",
		"node-role.kubernetes.io/api-server",
	} {
		if _, ok := labels[k]; ok {
			return "control-plane"
		}
	}
	if _, ok := labels["node-role.kubernetes.io/bastion"]; ok {
		return "bastion"
	}
	if len(labels) > 0 {
		return "node"
	}
	return ""
}
