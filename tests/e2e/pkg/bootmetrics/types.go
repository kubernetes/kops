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

package bootmetrics

import "time"

// EventName identifies a milestone in a node's lifecycle from cloud instance
// creation through Kubernetes Node readiness.
type EventName string

const (
	// EventInstanceCreated is the cloud provider creation/launch timestamp for the VM.
	EventInstanceCreated EventName = "instance_created"
	// EventInstanceStarted is the cloud provider's last-start timestamp (when reported, e.g. GCE).
	EventInstanceStarted EventName = "instance_started"
	// EventKernelBoot is the earliest timestamp in the node's kernel/systemd journal.
	EventKernelBoot EventName = "kernel_boot"
	// EventNetworkOnline is when systemd reached network-online.target.
	EventNetworkOnline EventName = "network_online"
	// EventStartupScriptStart is when the kOps nodeup bootstrap script began running.
	EventStartupScriptStart EventName = "startup_script_start"
	// EventNodeupStart is when kops-configuration.service (nodeup) started.
	EventNodeupStart EventName = "nodeup_start"
	// EventNodeupConfigReady is when nodeup obtained its config and began downloading/applying assets.
	// On worker nodes this separates waiting for kops-controller from actual node provisioning.
	EventNodeupConfigReady EventName = "nodeup_config_ready"
	// EventContainerdStarted is when containerd.service became active.
	EventContainerdStarted EventName = "containerd_started"
	// EventKubeletStarted is when nodeup restarted kubelet.service (or systemd started it).
	EventKubeletStarted EventName = "kubelet_started"
	// EventNodeupFinished is when kops-configuration.service exited successfully.
	EventNodeupFinished EventName = "nodeup_finished"
	// EventNodeRegistered is the Kubernetes Node object's metadata.creationTimestamp.
	EventNodeRegistered EventName = "node_registered"
	// EventNodeReady is when the Kubernetes Node transitioned to Ready=True.
	EventNodeReady EventName = "node_ready"
	// EventNetworkReady is when the Kubernetes Node transitioned to NetworkUnavailable=False.
	EventNetworkReady EventName = "network_ready"
)

// Metric names reported per node and aggregated across roles.
const (
	MetricInstanceToReady        = "instance_created_to_node_ready_seconds"
	MetricInstanceToNetworkReady = "instance_created_to_network_ready_seconds"
	MetricInstanceToKernelBoot   = "instance_created_to_kernel_boot_seconds"
	MetricKernelToNetworkOnline  = "kernel_boot_to_network_online_seconds"
	MetricKernelToStartupScript  = "kernel_boot_to_startup_script_seconds"
	MetricStartupScriptToNodeup  = "startup_script_to_nodeup_start_seconds"
	MetricNodeupConfigWait       = "nodeup_config_wait_seconds"
	MetricNodeupApply            = "nodeup_config_to_kubelet_seconds"
	MetricNodeupTotal            = "nodeup_total_seconds"
	MetricKubeletToRegistered    = "kubelet_to_node_registered_seconds"
	MetricRegisteredToReady      = "node_registered_to_node_ready_seconds"
	MetricKernelToReady          = "kernel_boot_to_node_ready_seconds"
)

// Event is a single timestamped milestone extracted from cluster artifacts.
type Event struct {
	Name      EventName `json:"name"`
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`
}

// NodeMetrics holds the extracted boot events and derived phase durations for one node.
type NodeMetrics struct {
	Name          string             `json:"name"`
	InstanceGroup string             `json:"instanceGroup,omitempty"`
	Role          string             `json:"role,omitempty"`
	MachineType   string             `json:"machineType,omitempty"`
	Ready         bool               `json:"ready"`
	Events        []Event            `json:"events"`
	Durations     map[string]float64 `json:"durationsSeconds,omitempty"`
}

// MetricSummary aggregates a single duration metric across a group of nodes.
type MetricSummary struct {
	Count      int     `json:"count"`
	MinSeconds float64 `json:"minSeconds"`
	P50Seconds float64 `json:"p50Seconds"`
	MaxSeconds float64 `json:"maxSeconds"`
}

// Report is the top-level artifact written to boot-metrics.json.
type Report struct {
	Nodes   []NodeMetrics                       `json:"nodes"`
	Summary map[string]map[string]MetricSummary `json:"summary,omitempty"`
}
