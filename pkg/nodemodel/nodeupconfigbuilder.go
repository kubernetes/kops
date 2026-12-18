/*
Copyright 2024 The Kubernetes Authors.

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

package nodemodel

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/kops/pkg/apis/kops"
	kopsmodel "k8s.io/kops/pkg/apis/kops/model"
	"k8s.io/kops/pkg/apis/nodeup"
	"k8s.io/kops/pkg/assets"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/pkg/nodelabels"
	"k8s.io/kops/pkg/wellknownports"
	"k8s.io/kops/pkg/wellknownservices"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/architectures"
	"k8s.io/kops/util/pkg/vfs"
)

type nodeUpConfigBuilder struct {
	assetBuilder               *assets.AssetBuilder
	channelsManifest           string
	configBase                 vfs.Path
	cluster                    *kops.Cluster
	etcdManifests              map[string][]string
	instanceGroups             []*kops.InstanceGroup
	images                     map[kops.InstanceGroupRole]map[architectures.Architecture][]*nodeup.Image
	encryptionConfigSecretHash string
}

// NewNodeUpConfigBuilder builds the per-instance-group nodeup configuration. instanceGroups is
// the cluster's full set, which some decisions need: where the scheduled cluster components are
// placed depends on what the other instance groups claim.
func NewNodeUpConfigBuilder(cluster *kops.Cluster, instanceGroups []*kops.InstanceGroup, assetBuilder *assets.AssetBuilder, encryptionConfigSecretHash string) (model.NodeUpConfigBuilder, error) {
	configBase, err := vfs.Context.BuildVfsPath(cluster.Spec.ConfigStore.Base)
	if err != nil {
		return nil, fmt.Errorf("error parsing configStore.base %q: %v", cluster.Spec.ConfigStore.Base, err)
	}

	// Must match channelsManifestPath in pkg/model/components/channels/model.go.
	channelsManifest := configBase.Join("manifests/channels/kops-channels.yaml").Path()

	etcdManifests := map[string][]string{}
	images := map[kops.InstanceGroupRole]map[architectures.Architecture][]*nodeup.Image{}

	for _, role := range kops.AllInstanceGroupRoles {
		isControlPlaneType := role.IsControlPlaneType()
		hasControlPlane := role.HasControlPlane()
		hasAPIServer := role.HasAPIServer()
		hasScheduler := role.HasScheduler()
		hasKCM := role.HasKubeControllerManager()

		images[role] = make(map[architectures.Architecture][]*nodeup.Image)
		if kopsmodel.IsBaseURL(cluster.Spec.KubernetesVersion) {
			// When using a custom version, we want to preload the images over http
			components := []string{"kube-proxy"}
			if hasControlPlane {
				components = append(components, "kube-apiserver", "kube-controller-manager", "kube-scheduler")
			} else if hasAPIServer {
				components = append(components, "kube-apiserver")
			} else if hasScheduler {
				components = append(components, "kube-scheduler")
			} else if hasKCM {
				components = append(components, "kube-controller-manager")
			}

			for _, arch := range architectures.GetSupported() {
				for _, component := range components {
					baseURL, err := url.Parse(cluster.Spec.KubernetesVersion)
					if err != nil {
						return nil, err
					}

					baseURL.Path = path.Join(baseURL.Path, "/bin/linux", string(arch), component+".tar")

					asset, err := assetBuilder.RemapFile(baseURL, nil)
					if err != nil {
						return nil, err
					}

					image := &nodeup.Image{
						Sources: []string{asset.DownloadURL.String()},
						Hash:    asset.SHAValue.Hex(),
					}
					images[role][arch] = append(images[role][arch], image)
				}
			}
		}

		// `docker load` our images when using a KOPS_BASE_URL, so we
		// don't need to push/pull from a registry
		if os.Getenv("KOPS_BASE_URL") != "" && isControlPlaneType {
			for _, arch := range architectures.GetSupported() {
				for _, name := range []string{"kops-controller", "kops-channels", "dns-controller", "kube-apiserver-healthcheck"} {
					baseURL, err := url.Parse(os.Getenv("KOPS_BASE_URL"))
					if err != nil {
						return nil, err
					}

					baseURL.Path = path.Join(baseURL.Path, "/images/"+name+"-"+string(arch)+".tar.gz")

					asset, err := assetBuilder.RemapFile(baseURL, nil)
					if err != nil {
						return nil, err
					}

					image := &nodeup.Image{
						Sources: []string{asset.DownloadURL.String()},
						Hash:    asset.SHAValue.Hex(),
					}
					images[role][arch] = append(images[role][arch], image)
				}
			}
		} else if os.Getenv("KOPS_BASE_URL") != "" && hasAPIServer {
			for _, arch := range architectures.GetSupported() {
				for _, name := range []string{"kube-apiserver-healthcheck"} {
					baseURL, err := url.Parse(os.Getenv("KOPS_BASE_URL"))
					if err != nil {
						return nil, err
					}

					baseURL.Path = path.Join(baseURL.Path, "/images/"+name+"-"+string(arch)+".tar.gz")

					asset, err := assetBuilder.RemapFile(baseURL, nil)
					if err != nil {
						return nil, err
					}

					image := &nodeup.Image{
						Sources: []string{asset.DownloadURL.String()},
						Hash:    asset.SHAValue.Hex(),
					}
					images[role][arch] = append(images[role][arch], image)
				}
			}
		}
	}

	// etcd manifests are keyed by instance group name, so collecting them is independent of role.
	for _, etcdCluster := range cluster.Spec.EtcdClusters {
		for _, member := range etcdCluster.Members {
			instanceGroup := fi.ValueOf(member.InstanceGroup)
			etcdManifest := fmt.Sprintf("manifests/etcd/%s-%s.yaml", etcdCluster.Name, instanceGroup)
			entry := configBase.Join(etcdManifest).Path()
			if !slices.Contains(etcdManifests[instanceGroup], entry) {
				etcdManifests[instanceGroup] = append(etcdManifests[instanceGroup], entry)
			}
		}
	}

	configBuilder := nodeUpConfigBuilder{
		assetBuilder:               assetBuilder,
		channelsManifest:           channelsManifest,
		configBase:                 configBase,
		cluster:                    cluster,
		instanceGroups:             instanceGroups,
		etcdManifests:              etcdManifests,
		images:                     images,
		encryptionConfigSecretHash: encryptionConfigSecretHash,
	}

	return &configBuilder, nil
}

// imagesForRole returns the images to preload on an instance with the given role.
//
// The images are computed per individual role, so a composite role such as
// "APIServer,Scheduler" gets the union of the images for each of its roles, with images shared
// between them (kube-proxy, the kOps images) listed once.
func (n *nodeUpConfigBuilder) imagesForRole(role kops.InstanceGroupRole) map[architectures.Architecture][]*nodeup.Image {
	roles := role.Roles()
	if len(roles) == 1 {
		return n.images[roles[0]]
	}

	var merged map[architectures.Architecture][]*nodeup.Image
	seen := make(map[architectures.Architecture]map[string]bool)
	for _, r := range roles {
		for arch, images := range n.images[r] {
			if merged == nil {
				merged = make(map[architectures.Architecture][]*nodeup.Image)
			}
			if seen[arch] == nil {
				seen[arch] = make(map[string]bool)
			}
			for _, image := range images {
				key := image.Hash + "|" + strings.Join(image.Sources, ",")
				if seen[arch][key] {
					continue
				}
				seen[arch][key] = true
				merged[arch] = append(merged[arch], image)
			}
		}
	}
	return merged
}

// BuildConfig returns the NodeUp config and auxiliary config.
func (n *nodeUpConfigBuilder) BuildConfig(ig *kops.InstanceGroup, wellKnownAddresses model.WellKnownAddresses, keysets map[string]*fi.Keyset) (*nodeup.Config, *nodeup.BootConfig, error) {
	cluster := n.cluster

	if ig == nil {
		return nil, nil, fmt.Errorf("instanceGroup cannot be nil")
	}

	role := ig.Spec.Role
	if role == "" {
		return nil, nil, fmt.Errorf("cannot determine role for instance group: %v", ig.ObjectMeta.Name)
	}

	isMaster := role.HasControlPlane()
	hasAPIServer := isMaster || role.HasAPIServer()

	// hostsEtcd is true when this instance group backs an etcd member. etcd can be co-located
	// with any control-plane role, so membership -- not role -- decides which instances receive
	// the etcd manifests, cluster names and etcd-manager/peer CAs. The role checks are kept
	// alongside it so existing clusters, where a control-plane group may carry etcd material
	// without being referenced as a member, are unaffected.
	hostsEtcd := isMaster || role.HasEtcd() || isEtcdMember(cluster, ig.ObjectMeta.Name)

	config, bootConfig := nodeup.NewConfig(cluster, ig)

	// A kube-apiserver that serves only the local kube-scheduler does not need a watch cache for
	// the other resource types. The flag has no effect when the watch cache is off.
	if config.APIServerConfig != nil && config.APIServerConfig.KubeAPIServer != nil &&
		watchCacheEnabled(config.APIServerConfig.KubeAPIServer) &&
		servesOnlyLocalScheduler(cluster, n.instanceGroups, ig) {
		// Copy the configuration. The cluster spec and the other instance groups share it.
		kubeAPIServer := *config.APIServerConfig.KubeAPIServer
		kubeAPIServer.WatchCacheSizes = schedulerOnlyWatchCacheSizes(kubeAPIServer.WatchCacheSizes)
		config.APIServerConfig.KubeAPIServer = &kubeAPIServer
	}

	igModel, err := kopsmodel.ForInstanceGroup(cluster, ig)
	if err != nil {
		return nil, nil, fmt.Errorf("building instance group model: %w", err)
	}

	if !hasAPIServer && n.assetBuilder.KubeletSupportedVersion != "" {
		// Set kubernetes version to avoid spurious rolling-update
		config.KubernetesVersion = n.assetBuilder.KubeletSupportedVersion

		// TODO: Rename KubernetesVersion to ControlPlaneVersion

		if err := igModel.ForceKubernetesVersion(n.assetBuilder.KubeletSupportedVersion); err != nil {
			return nil, nil, err
		}
	}

	kubernetesAssets, err := BuildKubernetesFileAssets(igModel, n.assetBuilder)
	if err != nil {
		return nil, nil, err
	}
	config.Assets = make(map[architectures.Architecture][]string)
	for _, arch := range architectures.GetSupported() {
		config.Assets[arch] = []string{}
		for _, a := range kubernetesAssets.KubernetesFileAssets[arch] {
			config.Assets[arch] = append(config.Assets[arch], a.CompactString())
		}
	}

	if !role.HasBastion() {
		if err := loadCertificates(keysets, fi.CertificateIDCA, config, true); err != nil {
			return nil, nil, err
		}
		if keysets["etcd-clients-ca-cilium"] != nil {
			if err := loadCertificates(keysets, "etcd-clients-ca-cilium", config, true); err != nil {
				return nil, nil, err
			}
		}

		if hostsEtcd {
			if err := loadCertificates(keysets, "etcd-clients-ca", config, true); err != nil {
				return nil, nil, err
			}
			for _, etcdCluster := range cluster.Spec.EtcdClusters {
				k := etcdCluster.Name
				if err := loadCertificates(keysets, "etcd-manager-ca-"+k, config, true); err != nil {
					return nil, nil, err
				}
				if err := loadCertificates(keysets, "etcd-peers-ca-"+k, config, true); err != nil {
					return nil, nil, err
				}
				if k != "events" && k != "main" && k != "leases" {
					if err := loadCertificates(keysets, "etcd-clients-ca-"+k, config, true); err != nil {
						return nil, nil, err
					}
				}
			}
		}
		if isMaster || role.HasAPIServer() {
			if keysets["service-account"] != nil {
				config.KeypairIDs["service-account"] = keysets["service-account"].Primary.Id
			}
			if keysets[fi.DiscoveryCAID] != nil {
				config.KeypairIDs[fi.DiscoveryCAID] = keysets[fi.DiscoveryCAID].Primary.Id
			}
		}
		if !hostsEtcd {
			if keysets["etcd-client-cilium"] != nil {
				config.KeypairIDs["etcd-client-cilium"] = keysets["etcd-client-cilium"].Primary.Id
			}
		}

		if hasAPIServer {
			if err := loadCertificates(keysets, "apiserver-aggregator-ca", config, true); err != nil {
				return nil, nil, err
			}
			if keysets["etcd-clients-ca"] != nil {
				if err := loadCertificates(keysets, "etcd-clients-ca", config, true); err != nil {
					return nil, nil, err
				}
			}
			config.KeypairIDs["service-account"] = keysets["service-account"].Primary.Id

			config.APIServerConfig.EncryptionConfigSecretHash = n.encryptionConfigSecretHash
			serviceAccountPublicKeys, err := keysets["service-account"].ToPublicKeys()
			if err != nil {
				return nil, nil, fmt.Errorf("encoding service-account keys: %w", err)
			}
			config.APIServerConfig.ServiceAccountPublicKeys = serviceAccountPublicKeys
		} else {
			if role.HasKubeControllerManager() || role.HasScheduler() {
				if err := loadCertificates(keysets, "apiserver-aggregator-ca", config, false); err != nil {
					return nil, nil, err
				}
			}
			if role.HasKubeControllerManager() {
				if keysets["service-account"] != nil {
					config.KeypairIDs["service-account"] = keysets["service-account"].Primary.Id
				}
			}
			for _, key := range []string{"kubelet", "kube-proxy", "kube-router"} {
				if keysets[key] != nil {
					config.KeypairIDs[key] = keysets[key].Primary.Id
				}
			}
		}
	}

	if hasAPIServer {
		config.ApiserverAdditionalIPs = wellKnownAddresses[wellknownservices.KubeAPIServer]
	}

	// Set API server address to an IP from the cluster network CIDR
	controlPlaneIPs, err := selectControlPlaneIPs(cluster, wellKnownAddresses[wellknownservices.KubeAPIServer])
	if err != nil {
		return nil, nil, err
	}

	// Bake control-plane IPs into /etc/hosts (for api.internal and kops-controller.internal):
	//   - non-CP roles in any cluster that exposes kops-controller on the API LB,
	//   - any role on clouds without DNS-based kops-controller discovery.
	// CP nodes get api.internal=127.0.0.1 from etc_hosts.go's IsMaster branch and don't
	// connect to kops-controller.internal externally, so they don't need APIServerIPs.
	if cluster.UsesLoadBalancerForKopsController() && !ig.RunsAPIServer() {
		bootConfig.APIServerIPs = controlPlaneIPs
	} else {
		switch cluster.GetCloudProvider() {
		case kops.CloudProviderHetzner, kops.CloudProviderScaleway, kops.CloudProviderDO, kops.CloudProviderMetal:
			bootConfig.APIServerIPs = controlPlaneIPs
		}
	}

	// Bake Etcd LB IPs into /etc/hosts if etcd is not local and there is an API Server.
	if role.HasAPIServer() {
		if len(wellKnownAddresses[wellknownservices.EtcdMain]) > 0 {
			if len(wellKnownAddresses[wellknownservices.EtcdMain]) > 1 {
				return nil, nil, fmt.Errorf("we currently do not support multiple Etcd IPs")
			}
			bootConfig.EtcdIPs = wellKnownAddresses[wellknownservices.EtcdMain]
		}
	}

	useConfigServer := !ig.IsControlPlaneType()
	if useConfigServer {
		bootConfig.ConfigServer = buildConfigServerOptions(cluster.ObjectMeta.Name, config.CAs[fi.CertificateIDCA], bootConfig.APIServerIPs)
		delete(config.CAs, fi.CertificateIDCA)
	} else {
		bootConfig.ConfigBase = new(n.configBase.Path())
	}

	// A composite role such as "APIServer,Scheduler" matches anything declared for any one of
	// its roles; the static manifests and files are declared per individual role.
	for _, manifest := range n.assetBuilder.StaticManifests() {
		if !slices.ContainsFunc(role.Roles(), manifest.AppliesToRole) {
			continue
		}

		config.StaticManifests = append(config.StaticManifests, &nodeup.StaticManifest{
			Key:  manifest.Key,
			Path: manifest.Path,
		})
	}

	for _, staticFile := range n.assetBuilder.StaticFiles() {
		if !slices.ContainsFunc(staticFile.Roles, role.HasRole) {
			continue
		}

		config.FileAssets = append(config.FileAssets, kops.FileAssetSpec{
			Content: staticFile.Content,
			Path:    staticFile.Path,
		})
	}

	config.Images = n.imagesForRole(role)

	if hostsEtcd {
		for _, etcdCluster := range cluster.Spec.EtcdClusters {
			config.EtcdClusterNames = append(config.EtcdClusterNames, etcdCluster.Name)
		}
		config.EtcdManifests = n.etcdManifests[ig.Name]
	}
	// Historically every instance group with an API server ran kops-channels. When the cluster
	// places the scheduled components explicitly, only the groups that claim one need to: the
	// others would apply the channel redundantly and hold a cluster-admin kubeconfig they have
	// no use for. Control-plane groups always run it, since they install the addons.
	runsChannels := isMaster || role.HasAPIServer()
	if n.usesExplicitComponents() {
		config.ChannelsNodeLabels = nodelabels.ChannelsNodeLabels(cluster, n.instanceGroups, ig)
		runsChannels = isMaster || len(config.ChannelsNodeLabels) > 0
	}
	if runsChannels {
		config.ChannelsManifest = n.channelsManifest
	}

	if cluster.Spec.CloudProvider.AWS != nil {
		if ig.Spec.WarmPool != nil || cluster.Spec.CloudProvider.AWS.WarmPool != nil {
			config.WarmPoolImages = n.buildWarmPoolImages(ig)
		}
	}

	config.Packages = append(config.Packages, cluster.Spec.Packages...)
	config.Packages = append(config.Packages, ig.Spec.Packages...)

	return config, bootConfig, nil
}

// isEtcdMember reports whether any etcd cluster member is hosted on the named instance group.
func isEtcdMember(cluster *kops.Cluster, instanceGroupName string) bool {
	for _, etcdCluster := range cluster.Spec.EtcdClusters {
		for _, member := range etcdCluster.Members {
			if fi.ValueOf(member.InstanceGroup) == instanceGroupName {
				return true
			}
		}
	}
	return false
}

// selectControlPlaneIPs narrows the addresses that reach the API server down to the ones a node
// in this cluster can actually connect to. Some of the addresses may be FQDNs or public IPs.
func selectControlPlaneIPs(cluster *kops.Cluster, apiserverAddresses []string) ([]string, error) {
	var controlPlaneIPs []string

	switch cluster.GetCloudProvider() {
	case kops.CloudProviderAWS, kops.CloudProviderHetzner, kops.CloudProviderOpenstack:
		// Use a private IP address that belongs to the cluster network CIDR, or any IPv6 addresses (some additional addresses may be FQDNs or public IPs)
		for _, additionalIP := range apiserverAddresses {
			for _, networkCIDR := range append(cluster.Spec.Networking.AdditionalNetworkCIDRs, cluster.Spec.Networking.NetworkCIDR) {
				cidr, err := netip.ParsePrefix(networkCIDR)
				if err != nil {
					return nil, fmt.Errorf("failed to parse network CIDR %q: %w", networkCIDR, err)
				}
				ip, err := netip.ParseAddr(additionalIP)
				if err != nil {
					continue
				}
				// Nodes in an IPv6-only cluster sit in subnets that have no IPv4 CIDR, so an IPv4
				// address is unroutable from them even though it is inside the network CIDR. Handing
				// one out only stalls bootstrap on an address that can never answer.
				if cluster.Spec.IsIPv6Only() && !ip.Is6() {
					continue
				}
				if cidr.Contains(ip) || ip.Is6() {
					controlPlaneIPs = append(controlPlaneIPs, additionalIP)
				}
			}
		}

	case kops.CloudProviderGCE:
		// Use the IP address of the internal load balancer (forwarding-rule)
		// Note that on GCE subnets have IP ranges, networks do not
		for _, apiserverIP := range apiserverAddresses {
			for _, subnet := range cluster.Spec.Networking.Subnets {
				cidr, err := netip.ParsePrefix(subnet.CIDR)
				if err != nil {
					return nil, fmt.Errorf("failed to parse subnet CIDR %q: %w", subnet.CIDR, err)
				}
				ip, err := netip.ParseAddr(apiserverIP)
				if err != nil {
					continue
				}
				if cidr.Contains(ip) {
					controlPlaneIPs = append(controlPlaneIPs, apiserverIP)
				}
			}
		}

	case kops.CloudProviderDO, kops.CloudProviderScaleway, kops.CloudProviderAzure, kops.CloudProviderMetal:
		// Use any IP address that is found (including public ones)
		controlPlaneIPs = append(controlPlaneIPs, apiserverAddresses...)
	}

	return controlPlaneIPs, nil
}

func buildConfigServerOptions(clusterName string, caCertificates string, apiserverIPs []string) *nodeup.ConfigServerOptions {
	kopsControllerName := "kops-controller.internal." + clusterName
	hosts := []string{kopsControllerName}

	configServer := &nodeup.ConfigServerOptions{
		CACertificates: caCertificates,
	}
	if len(apiserverIPs) > 0 {
		hosts = apiserverIPs
		configServer.TLSServerName = kopsControllerName
	}

	for _, host := range hosts {
		baseURL := url.URL{
			Scheme: "https",
			Host:   net.JoinHostPort(host, strconv.Itoa(wellknownports.KopsControllerPort)),
			Path:   "/",
		}
		configServer.Servers = append(configServer.Servers, baseURL.String())
	}

	return configServer
}

func loadCertificates(keysets map[string]*fi.Keyset, name string, config *nodeup.Config, includeKeypairID bool) error {
	keyset := keysets[name]
	if keyset == nil {
		return fmt.Errorf("key %q not found", name)
	}
	certificates, err := keyset.ToCertificateBytes()
	if err != nil {
		return fmt.Errorf("failed to read %q certificates: %w", name, err)
	}
	config.CAs[name] = string(certificates)
	if includeKeypairID {
		if keyset.Primary == nil || keyset.Primary.Id == "" {
			return fmt.Errorf("key %q did not have primary id set", name)
		}
		config.KeypairIDs[name] = keyset.Primary.Id
	}
	return nil
}

// buildWarmPoolImages returns a list of container images that should be pre-pulled during instance pre-initialization
func (n *nodeUpConfigBuilder) buildWarmPoolImages(ig *kops.InstanceGroup) []string {
	if ig == nil || ig.Spec.Role.HasControlPlane() {
		return nil
	}

	images := map[string]bool{}

	// Add component and addon images that impact startup time
	// TODO: Exclude images that only run on control-plane nodes in a generic way
	desiredImagePrefixes := []string{
		// Ignore images hosted in private ECR repositories as containerd cannot actually pull these
		// "602401143452.dkr.ecr.us-west-2.amazonaws.com/", // Amazon VPC CNI
		// Ignore images hosted on docker.io until a solution for rate limiting is implemented
		//"docker.io/calico/",
		//"docker.io/cilium/",
		//"docker.io/cloudnativelabs/kube-router:",
		"registry.k8s.io/kube-proxy:",
		"registry.k8s.io/provider-aws/",
		"registry.k8s.io/sig-storage/csi-node-driver-registrar:",
		"registry.k8s.io/sig-storage/livenessprobe:",
		"quay.io/calico/",
		"quay.io/cilium/",
		"quay.io/coreos/flannel:",
		"quay.io/weaveworks/",
	}
	assetBuilder := n.assetBuilder
	if assetBuilder != nil {
		// Add kops-managed images
		for _, image := range assetBuilder.ImageAssets() {
			for _, prefix := range desiredImagePrefixes {
				remappedPrefix := assets.NormalizeImage(assetBuilder, prefix)
				if strings.HasPrefix(image.DownloadLocation, remappedPrefix) {
					images[image.DownloadLocation] = true
				}
			}
		}

		// Add ig-level extra images
		if ig.Spec.WarmPool != nil && len(ig.Spec.WarmPool.AdditionalImages) > 0 {
			for _, image := range ig.Spec.WarmPool.AdditionalImages {
				remapped := assets.NormalizeImage(assetBuilder, image)
				images[remapped] = true
			}
		}
	}

	var unique []string
	for image := range images {
		unique = append(unique, image)
	}
	sort.Strings(unique)

	return unique
}

// usesExplicitComponents reports whether any instance group configures
// spec.components. While none does, the cluster-wide default in the shared kops-channels
// manifest applies and nothing needs to be sent per instance group.
func (n *nodeUpConfigBuilder) usesExplicitComponents() bool {
	for _, ig := range n.instanceGroups {
		if ig.Spec.Components != nil {
			return true
		}
	}
	return false
}
