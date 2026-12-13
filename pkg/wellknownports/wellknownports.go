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

package wellknownports

const (
	// KubeAPIServer is the port where kube-apiserver listens.
	KubeAPIServer = 443

	// BGP is the port used by the BGP routing protocol (Calico node-to-node mesh).
	BGP = 179

	// EtcdMetricsPort is used to serve etcd metrics
	EtcdMetricsPort = 2382

	// EtcdEventsMetricsPort is used to serve etcd metrics for the events etcd
	EtcdEventsMetricsPort = 2384

	// KopsChannelsHealthCheck is the loopback port the kops-channels static pod serves /readyz on.
	KopsChannelsHealthCheck = 3986

	// NodeupChallenge is the port where nodeup listens for challenges.
	NodeupChallenge = 3987

	// KopsControllerPort is the port where kops-controller listens.
	KopsControllerPort = 3988

	// KopsControllerHealthCheck is the loopback port where kops-controller serves /healthz and /readyz.
	KopsControllerHealthCheck = 4007

	// KopsControllerMetricsPort is the loopback port where kops-controller serves Prometheus /metrics.
	KopsControllerMetricsPort = 4008

	// NodeLocalDNSHealthCheck is the port where the node-local-dns health check listens.
	NodeLocalDNSHealthCheck = 3989

	// KubeAPIServerHealthCheck is the port where kube-apiserver-healthcheck listens.
	KubeAPIServerHealthCheck = 3990

	EtcdCiliumGRPC                  = 3991
	EtcdCiliumQuarantinedClientPort = 3992

	// DNSControllerGossipMemberlist was the port where dns-controller listened for the memberlist-backed gossip.
	//
	// Deprecated: gossip DNS support was removed in kOps 1.37; retained so the port is not reused.
	DNSControllerGossipMemberlist = 3993

	// EtcdMainQuarantinedClientPort is the port used by etcd when quarantined, for the main etcd
	EtcdMainQuarantinedClientPort = 3994

	// EtcdEventsQuarantinedClientPort is the port used by etcd when quarantined, for the events etcd
	EtcdEventsQuarantinedClientPort = 3995

	// EtcdLeasesQuarantinedClientPort is the port used by etcd when quarantined, for the leases etcd
	EtcdLeasesQuarantinedClientPort = 4005

	// EtcdMainGRPC is the GRPC port used by etcd-manager, for the main etcd
	EtcdMainGRPC = 3996

	// EtcdEventsGRPC is the GRPC port used by etcd-manager, for the events etcd
	EtcdEventsGRPC = 3997

	// EtcdLeasesGRPC is the GRPC port used by etcd-manager, for the leases etcd
	EtcdLeasesGRPC = 4006

	// DNSControllerGossipWeaveMesh was the port where dns-controller listened for the weave-mesh-backed gossip.
	//
	// Deprecated: gossip DNS support was removed in kOps 1.37; retained so the port is not reused.
	DNSControllerGossipWeaveMesh = 3998

	// ProtokubeGossipWeaveMesh was the port where protokube listened for the weave-mesh-backed gossip.
	//
	// Deprecated: gossip DNS support was removed in kOps 1.37; retained so the port is not reused.
	ProtokubeGossipWeaveMesh = 3999

	// ProtokubeGossipMemberlist was the port where protokube listened for the memberlist-backed gossip.
	//
	// Deprecated: gossip DNS support was removed in kOps 1.37; retained so the port is not reused.
	ProtokubeGossipMemberlist = 4000

	// EtcdMainClientPort is the client port for the main etcd cluster
	EtcdMainClientPort = 4001
	// EtcdEventsClientPort is the client port for the events etcd cluster
	EtcdEventsClientPort = 4002
	// EtcdCiliumClientPort is the port were the Cilium etcd cluster listens
	EtcdCiliumClientPort = 4003
	// EtcdLeasesClientPort is the client port for the leases etcd cluster
	EtcdLeasesClientPort = 4004

	// EtcdMainPeerPort is the peer port for the main etcd cluster
	EtcdMainPeerPort = 2380
	// EtcdEventsPeerPort is the peer port for the events etcd cluster
	EtcdEventsPeerPort = 2381
	// EtcdCiliumPeerPort is the peer port for the cilium etcd cluster
	EtcdCiliumPeerPort = 2382
	// EtcdLeasesPeerPort is the peer port for the leases etcd cluster
	EtcdLeasesPeerPort = 2383

	// CiliumOperatorPrometheusPort is the port the Cilium Operator exposes metrics
	CiliumPrometheusOperatorPort = 6942

	// CiliumPrometheusPort is the default port where Cilium exposes metrics
	CiliumPrometheusPort = 9090

	// CiliumHubblePrometheusPort is the default port where Hubble exposes metrics
	CiliumHubblePrometheusPort = 9965

	// VxlanUDP is the port used by VXLAN tunneling over UDP
	VxlanUDP = 8472

	// GeneveUDP is the port used by Geneve tunneling over UDP
	GeneveUDP = 6081

	// FlannelUDP is the port used by the Flannel udp backend
	FlannelUDP = 8285

	// AWSLBCMetricsPort is reserved for the AWS Load Balancer Controller's metrics.
	AWSLBCMetricsPort = 9442

	// KarpenterMetricsPort is reserved for the metrics of Karpenter, when it runs on the host network.
	KarpenterMetricsPort = 9444

	// KarpenterHealthPort is reserved for the health probes of Karpenter, when it runs on the host network.
	KarpenterHealthPort = 9445

	// KubeletAPI is the port where kubelet listens
	KubeletAPI = 10250

	// KubeProxyMetricsPort is used by kube-proxy to expose metrics
	KubeProxyMetricsPort = 10249

	// KubeSchedulerMetricsPort is used by kube-scheduler to expose metrics
	KubeSchedulerMetricsPort = 10259

	// KubeControllerManagerMetricsPort is used by kube-controller-manager to expose metrics
	KubeControllerManagerMetricsPort = 10257

	// NodeExporterMetricsPort is used by node-exporter to expose node metrics
	NodeExporterMetricsPort = 9100
)

type PortRange struct {
	Min int
	Max int
}

func ETCDPortRanges() []PortRange {
	return []PortRange{
		{Min: 3994, Max: 3997},
		{Min: 4005, Max: 4006},
	}
}
