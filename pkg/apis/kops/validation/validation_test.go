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

package validation

import (
	"net"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/utils/ptr"
)

func Test_Validate_DNS(t *testing.T) {
	for _, name := range []string{"test.-", "!", "-"} {
		errs := validation.IsDNS1123Subdomain(name)
		if len(errs) == 0 {
			t.Fatalf("Expected errors validating name %q", name)
		}
	}
}

func Test_Validate_CloudDNSTopology(t *testing.T) {
	grid := []struct {
		Name           string
		CloudProvider  kops.CloudProviderSpec
		DNS            kops.DNSType
		ExpectedErrors []string
	}{
		{
			// Legacy gossip clusters are no longer supported
			Name:           "cluster.k8s.local",
			CloudProvider:  kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			DNS:            kops.DNSTypePublic,
			ExpectedErrors: []string{"Forbidden::spec.networking.topology.dns.type"},
		},
		{
			// .k8s.local names are fine with dns=none
			Name:          "cluster.k8s.local",
			CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			DNS:           kops.DNSTypeNone,
		},
		{
			Name:          "cluster.example.com",
			CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			DNS:           kops.DNSTypePublic,
		},
		{
			// Azure only supports dns=none
			Name:           "cluster.example.com",
			CloudProvider:  kops.CloudProviderSpec{Azure: &kops.AzureSpec{}},
			DNS:            kops.DNSTypePublic,
			ExpectedErrors: []string{"Forbidden::spec.networking.topology.dns.type"},
		},
	}

	for _, g := range grid {
		cluster := &kops.Cluster{
			Spec: kops.ClusterSpec{
				CloudProvider: g.CloudProvider,
				Networking: kops.NetworkingSpec{
					Topology: &kops.TopologySpec{
						DNS: g.DNS,
					},
				},
			},
		}
		cluster.Name = g.Name

		errs := validateCloudDNSTopology(cluster, field.NewPath("spec", "networking", "topology", "dns", "type"))
		testErrors(t, g.Name, errs, g.ExpectedErrors)
	}
}

func Test_Validate_GossipConfig(t *testing.T) {
	cluster := &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			GossipConfig:  &kops.GossipConfig{},
		},
	}
	errs := validateClusterSpec(&cluster.Spec, cluster, field.NewPath("spec"), false)
	testErrors(t, "gossipConfig", errs, []string{"Forbidden::spec.gossipConfig"})

	cluster = &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider:             kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			DNSControllerGossipConfig: &kops.DNSControllerGossipConfig{},
		},
	}
	errs = validateClusterSpec(&cluster.Spec, cluster, field.NewPath("spec"), false)
	testErrors(t, "dnsControllerGossipConfig", errs, []string{"Forbidden::spec.dnsControllerGossipConfig"})
}

func TestValidateCIDR(t *testing.T) {
	grid := []struct {
		Input          string
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Input: "192.168.0.1/32",
		},
		{
			Input:          "192.168.0.1",
			ExpectedErrors: []string{"Invalid value::CIDR"},
			ExpectedDetail: "Could not be parsed as a CIDR (did you mean \"192.168.0.1/32\")",
		},
		{
			Input:          "10.128.0.0/8",
			ExpectedErrors: []string{"Invalid value::CIDR"},
			ExpectedDetail: "Network contains bits outside prefix (did you mean \"10.0.0.0/8\")",
		},
		{
			Input:          "",
			ExpectedErrors: []string{"Invalid value::CIDR"},
		},
		{
			Input:          "invalid.example.com",
			ExpectedErrors: []string{"Invalid value::CIDR"},
			ExpectedDetail: "Could not be parsed as a CIDR",
		},
	}
	for _, g := range grid {
		errs := validateCIDR(field.NewPath("CIDR"), g.Input)

		testErrors(t, g.Input, errs, g.ExpectedErrors)

		if g.ExpectedDetail != "" {
			found := false
			for _, err := range errs {
				if err.Detail == g.ExpectedDetail {
					found = true
				}
			}
			if !found {
				for _, err := range errs {
					t.Logf("found detail: %q", err.Detail)
				}

				t.Errorf("did not find expected error %q", g.ExpectedDetail)
			}
		}
	}
}

func testErrors(t *testing.T, context interface{}, actual field.ErrorList, expectedErrors []string) {
	t.Helper()
	if len(expectedErrors) == 0 {
		if len(actual) != 0 {
			t.Errorf("unexpected errors from %q: %v", context, actual)
		}
	} else {
		errStrings := sets.NewString()
		for _, err := range actual {
			errStrings.Insert(err.Type.String() + "::" + err.Field)
		}

		for _, expected := range expectedErrors {
			if !errStrings.Has(expected) {
				t.Errorf("expected error %q from %v, was not found in %q", expected, context, errStrings.List())
			}
		}
	}
}

func TestValidateSubnets(t *testing.T) {
	grid := []struct {
		Input          []kops.ClusterSubnetSpec
		ExpectedErrors []string
	}{
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", Type: kops.SubnetTypePublic},
			},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", CIDR: "10.0.0.0/8", Type: kops.SubnetTypePublic},
			},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Required value::subnets[0].name"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", Type: kops.SubnetTypePublic},
				{Name: "a", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Duplicate value::subnets[1].name"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", ID: "a", Type: kops.SubnetTypePublic},
				{Name: "b", ID: "b", Type: kops.SubnetTypePublic},
			},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", ID: "a", Type: kops.SubnetTypePublic},
				{Name: "b", ID: "", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Forbidden::subnets[1].id"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", CIDR: "10.128.0.0/8", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Invalid value::subnets[0].cidr"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", IPv6CIDR: "2001:db8::/56", Type: kops.SubnetTypePublic},
			},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", IPv6CIDR: "10.0.0.0/8", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Invalid value::subnets[0].ipv6CIDR"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", IPv6CIDR: "::ffff:10.128.0.0", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Invalid value::subnets[0].ipv6CIDR"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", IPv6CIDR: "::ffff:10.128.0.0/8", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Invalid value::subnets[0].ipv6CIDR"},
		},
		{
			Input: []kops.ClusterSubnetSpec{
				{Name: "a", CIDR: "::ffff:10.128.0.0/8", Type: kops.SubnetTypePublic},
			},
			ExpectedErrors: []string{"Invalid value::subnets[0].cidr"},
		},
	}
	for _, g := range grid {
		cluster := &kops.Cluster{}
		cluster.Spec = kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Networking: kops.NetworkingSpec{
				NetworkCIDR: "10.0.0.0/8",
				Subnets:     g.Input,
			},
		}
		_, ipNet, _ := net.ParseCIDR(cluster.Spec.Networking.NetworkCIDR)
		errs := validateSubnets(cluster, cluster.Spec.Networking.Subnets, field.NewPath("subnets"), true, &cloudProviderConstraints{}, []*net.IPNet{ipNet}, nil, nil)

		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateKubeAPIServer(t *testing.T) {
	str := "foobar"
	authzMode := "RBAC,Webhook"

	grid := []struct {
		Input          kops.KubeAPIServerConfig
		Cluster        *kops.Cluster
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Input: kops.KubeAPIServerConfig{
				ProxyClientCertFile: &str,
			},
			ExpectedErrors: []string{
				"Forbidden::KubeAPIServer",
			},
			ExpectedDetail: "proxyClientCertFile and proxyClientKeyFile must both be specified (or neither)",
		},
		{
			Input: kops.KubeAPIServerConfig{
				ProxyClientKeyFile: &str,
			},
			ExpectedErrors: []string{
				"Forbidden::KubeAPIServer",
			},
			ExpectedDetail: "proxyClientCertFile and proxyClientKeyFile must both be specified (or neither)",
		},
		{
			Input: kops.KubeAPIServerConfig{
				ServiceNodePortRange: str,
			},
			ExpectedErrors: []string{
				"Invalid value::KubeAPIServer.serviceNodePortRange",
			},
		},
		{
			Input: kops.KubeAPIServerConfig{
				AuthorizationMode: &authzMode,
			},
			ExpectedErrors: []string{
				"Required value::KubeAPIServer.authorizationWebhookConfigFile",
			},
			ExpectedDetail: "Authorization mode Webhook requires authorizationWebhookConfigFile to be specified",
		},
		{
			Input: kops.KubeAPIServerConfig{
				AuthorizationMode: new("RBAC"),
			},
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					Authorization: &kops.AuthorizationSpec{
						RBAC: &kops.RBACAuthorizationSpec{},
					},
					KubernetesVersion: "1.35.0",
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
				},
			},
			ExpectedErrors: []string{
				"Required value::KubeAPIServer.authorizationMode",
			},
		},
		{
			Input: kops.KubeAPIServerConfig{
				AuthorizationMode: new("RBAC,Node"),
			},
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					Authorization: &kops.AuthorizationSpec{
						RBAC: &kops.RBACAuthorizationSpec{},
					},
					KubernetesVersion: "1.35.0",
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
				},
			},
		},
		{
			Input: kops.KubeAPIServerConfig{
				AuthorizationMode: new("RBAC,Node,Bogus"),
			},
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					Authorization: &kops.AuthorizationSpec{
						RBAC: &kops.RBACAuthorizationSpec{},
					},
					KubernetesVersion: "1.35.0",
					CloudProvider: kops.CloudProviderSpec{
						AWS: &kops.AWSSpec{},
					},
				},
			},
			ExpectedErrors: []string{
				"Unsupported value::KubeAPIServer.authorizationMode",
			},
		},
		{
			Input: kops.KubeAPIServerConfig{
				LogFormat: "no-json",
			},
			ExpectedErrors: []string{"Unsupported value::KubeAPIServer.logFormat"},
		},
		{
			Input: kops.KubeAPIServerConfig{
				AuthenticationConfigFile: "/foo/bar",
			},
			Cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					Authentication: &kops.AuthenticationSpec{
						OIDC: &kops.OIDCAuthenticationSpec{
							ClientID: new("foo"),
						},
					},
				},
			},
			ExpectedErrors: []string{"Forbidden::KubeAPIServer.authenticationConfigFile"},
		},
	}
	for _, g := range grid {
		if g.Cluster == nil {
			g.Cluster = &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubernetesVersion: "1.35.0",
				},
			}
		}
		errs := validateKubeAPIServer(&g.Input, g.Cluster, field.NewPath("KubeAPIServer"), true)

		testErrors(t, g.Input, errs, g.ExpectedErrors)

		if g.ExpectedDetail != "" {
			found := false
			for _, err := range errs {
				if err.Detail == g.ExpectedDetail {
					found = true
				}
			}
			if !found {
				for _, err := range errs {
					t.Logf("found detail: %q", err.Detail)
				}

				t.Errorf("did not find expected error %q", g.ExpectedDetail)
			}
		}
	}
}

func TestValidateKubeControllermanager(t *testing.T) {
	grid := []struct {
		Input          kops.KubeControllerManagerConfig
		Cluster        *kops.Cluster
		ExpectedErrors []string
		ExpectedDetail string
	}{
		{
			Input: kops.KubeControllerManagerConfig{
				ExperimentalClusterSigningDuration: &metav1.Duration{Duration: time.Hour},
			},
			ExpectedErrors: []string{
				"Forbidden::kubeControllerManager.experimentalClusterSigningDuration",
			},
			ExpectedDetail: "experimentalClusterSigningDuration has been replaced with clusterSigningDuration as of kubernetes 1.25",
		},
	}
	for _, g := range grid {
		if g.Cluster == nil {
			g.Cluster = &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubernetesVersion: "1.35.0",
				},
			}
		}
		errs := validateKubeControllerManager(&g.Input, g.Cluster, field.NewPath("kubeControllerManager"), true)

		testErrors(t, g.Input, errs, g.ExpectedErrors)

		if g.ExpectedDetail != "" {
			found := false
			for _, err := range errs {
				if err.Detail == g.ExpectedDetail {
					found = true
				}
			}
			if !found {
				for _, err := range errs {
					t.Logf("found detail: %q", err.Detail)
				}

				t.Errorf("did not find expected error %q", g.ExpectedDetail)
			}
		}
	}
}

func Test_Validate_Networking_Flannel(t *testing.T) {
	grid := []struct {
		Input          kops.FlannelNetworkingSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.FlannelNetworkingSpec{
				Backend: "udp",
			},
		},
		{
			Input: kops.FlannelNetworkingSpec{
				Backend: "vxlan",
			},
		},
		{
			Input: kops.FlannelNetworkingSpec{
				Backend: "",
			},
			ExpectedErrors: []string{"Required value::networking.flannel.backend"},
		},
		{
			Input: kops.FlannelNetworkingSpec{
				Backend: "nope",
			},
			ExpectedErrors: []string{"Unsupported value::networking.flannel.backend"},
		},
	}
	for _, g := range grid {
		cluster := &kops.Cluster{
			Spec: kops.ClusterSpec{
				KubernetesVersion: "1.35.0",
				Networking: kops.NetworkingSpec{
					NetworkCIDR:           "10.0.0.0/8",
					NonMasqueradeCIDR:     "100.64.0.0/10",
					PodCIDR:               "100.96.0.0/11",
					ServiceClusterIPRange: "100.64.0.0/13",
					Subnets: []kops.ClusterSubnetSpec{
						{
							Name: "sg-test",
							CIDR: "10.11.0.0/16",
							Type: "Public",
						},
					},
					Flannel: &g.Input,
				},
			},
		}

		errs := validateNetworking(cluster, &cluster.Spec.Networking, field.NewPath("networking"), true, &cloudProviderConstraints{})
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_Networking_Kindnet(t *testing.T) {
	grid := []struct {
		Input          kops.KindnetNetworkingSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.KindnetNetworkingSpec{
				Masquerade: &kops.KindnetMasqueradeSpec{
					Enabled: ptr.To(true),
				},
			},
		},
		{
			Input: kops.KindnetNetworkingSpec{
				Masquerade: &kops.KindnetMasqueradeSpec{
					Enabled:            ptr.To(true),
					NonMasqueradeCIDRs: []string{"10.0.0.0/24", "2001:db8::/64"},
				},
			},
		},
		{
			Input: kops.KindnetNetworkingSpec{
				Masquerade: &kops.KindnetMasqueradeSpec{
					Enabled:            ptr.To(true),
					NonMasqueradeCIDRs: []string{"a.b.c.d/24", "2001:db8::/64"},
				},
			},
			ExpectedErrors: []string{"Invalid value::networking.kindnet"},
		},
		{
			Input: kops.KindnetNetworkingSpec{
				Masquerade: &kops.KindnetMasqueradeSpec{
					Enabled:            ptr.To(false),
					NonMasqueradeCIDRs: []string{"a.b.c.d/24", "2001:db8::/64"},
				},
			},
			ExpectedErrors: []string{},
		},
	}

	for _, g := range grid {
		cluster := &kops.Cluster{
			Spec: kops.ClusterSpec{
				KubernetesVersion: "1.35.0",
				Networking: kops.NetworkingSpec{
					NetworkCIDR:           "10.0.0.0/8",
					NonMasqueradeCIDR:     "100.64.0.0/10",
					PodCIDR:               "100.96.0.0/11",
					ServiceClusterIPRange: "100.64.0.0/13",
					Subnets: []kops.ClusterSubnetSpec{
						{
							Name: "sg-test",
							CIDR: "10.11.0.0/16",
							Type: "Public",
						},
					},
					Kindnet: &g.Input,
				},
			},
		}

		errs := validateNetworking(cluster, &cluster.Spec.Networking, field.NewPath("networking"), true, &cloudProviderConstraints{})
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_Networking_OverlappingCIDR(t *testing.T) {
	grid := []struct {
		Name           string
		Networking     kops.NetworkingSpec
		ExpectedErrors []*field.Error
	}{
		{
			Name: "no-overlap",
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.0.0.0/8",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.64.10.0/24",
				ServiceClusterIPRange: "100.64.20.0/24",
				Subnets: []kops.ClusterSubnetSpec{
					{
						Name: "subnet-test",
						CIDR: "10.10.0.0/16",
						Type: "Public",
					},
				},
			},
		},
		{
			Name: "overlap-podcidr-and-servicecidr",
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.0.0.0/8",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.64.0.0/10",
				ServiceClusterIPRange: "100.64.0.0/13",
				Subnets: []kops.ClusterSubnetSpec{
					{
						Name: "subnet-test",
						CIDR: "10.10.0.0/16",
						Type: "Public",
					},
				},
			},
		},
		{
			Name: "overlap-servicecidr-and-subnetcidr",
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.0.0.0/8",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.64.10.0/24",
				ServiceClusterIPRange: "100.64.20.0/24",
				Subnets: []kops.ClusterSubnetSpec{
					{
						Name: "subnet-test",
						CIDR: "100.64.20.0/28",
						Type: "Public",
					},
				},
			},
			ExpectedErrors: []*field.Error{
				{
					Type:   field.ErrorTypeForbidden,
					Detail: `subnet "subnet-test" cidr "100.64.20.0/28" is not a subnet of the networkCIDR "10.0.0.0/8"`,
					Field:  "networking.subnets[0].cidr",
				},
				{
					Type:   field.ErrorTypeForbidden,
					Detail: `subnet "subnet-test" cidr "100.64.20.0/28" must not overlap serviceClusterIPRange "100.64.20.0/24"`,
					Field:  "networking.subnets[0].cidr",
				},
			},
		},
	}
	for _, g := range grid {
		t.Run(g.Name, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubernetesVersion: "1.35.0",
				},
			}
			cluster.Spec.Networking = g.Networking

			errs := validateNetworking(cluster, &cluster.Spec.Networking, field.NewPath("networking"), true, &cloudProviderConstraints{})
			testFieldErrors(t, errs, g.ExpectedErrors)
		})
	}
}

func testFieldErrors(t *testing.T, actual field.ErrorList, expectedErrors []*field.Error) {
	t.Helper()

	if len(actual) > len(expectedErrors) {
		t.Errorf("found unexpected errors: %+v", actual)
	}

	for _, expected := range expectedErrors {
		found := false
		for _, err := range actual {
			if expected.Type != "" && expected.Type != err.Type {
				continue
			}
			if expected.Detail != "" && expected.Detail != err.Detail {
				continue
			}
			if expected.Field != "" && expected.Field != err.Field {
				continue
			}
			found = true
		}
		if !found {
			t.Errorf("expected error %+v, was not found in errors: %+v", expected, actual)
		}
	}
}

func Test_Validate_AdditionalPolicies(t *testing.T) {
	grid := []struct {
		Input          map[string]string
		ExpectedErrors []string
	}{
		{
			Input: map[string]string{},
		},
		{
			Input: map[string]string{
				"control-plane": `[ { "Action": [ "s3:GetObject" ], "Resource": [ "*" ], "Effect": "Allow" } ]`,
			},
		},
		{
			Input: map[string]string{
				"notarole": `[ { "Action": [ "s3:GetObject" ], "Resource": [ "*" ], "Effect": "Allow" } ]`,
			},
			ExpectedErrors: []string{"Unsupported value::spec.additionalPolicies"},
		},
		{
			Input: map[string]string{
				"control-plane": `badjson`,
			},
			ExpectedErrors: []string{"Invalid value::spec.additionalPolicies[control-plane]"},
		},
		{
			Input: map[string]string{
				"control-plane": `[ { "Action": [ "s3:GetObject" ], "Resource": [ "*" ] } ]`,
			},
			ExpectedErrors: []string{"Required value::spec.additionalPolicies[control-plane][0].Effect"},
		},
		{
			Input: map[string]string{
				"control-plane": `[ { "Action": [ "s3:GetObject" ], "Resource": [ "*" ], "Effect": "allow" } ]`,
			},
			ExpectedErrors: []string{"Unsupported value::spec.additionalPolicies[control-plane][0].Effect"},
		},
	}
	for _, g := range grid {
		clusterSpec := &kops.ClusterSpec{
			KubernetesVersion:  "1.35.0",
			AdditionalPolicies: g.Input,
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.10.0.0/16",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.96.0.0/11",
				ServiceClusterIPRange: "100.64.0.0/13",
				Subnets: []kops.ClusterSubnetSpec{
					{
						Name: "subnet1",
						Type: kops.SubnetTypePublic,
						CIDR: "10.10.10.0/24",
					},
				},
			},
			EtcdClusters: []kops.EtcdClusterSpec{
				{
					Name: "main",
					Members: []kops.EtcdMemberSpec{
						{
							Name:          "us-test-1a",
							InstanceGroup: new("master-us-test-1a"),
						},
					},
				},
			},
		}
		errs := validateClusterSpec(clusterSpec, &kops.Cluster{Spec: *clusterSpec}, field.NewPath("spec"), true)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_Addons(t *testing.T) {
	grid := []struct {
		Input          []kops.AddonSpec
		ExpectedErrors []string
	}{
		{},
		{
			Input: []kops.AddonSpec{{Manifest: "s3://somebucket/example.yaml"}},
		},
		{
			Input:          []kops.AddonSpec{{Manifest: "file:///etc/kubernetes/kops/config/addons/extra.yaml"}},
			ExpectedErrors: []string{"Invalid value::spec.addons[0].manifest"},
		},
	}
	for _, g := range grid {
		clusterSpec := &kops.ClusterSpec{
			KubernetesVersion: "1.35.0",
			Addons:            g.Input,
			CloudProvider: kops.CloudProviderSpec{
				AWS: &kops.AWSSpec{},
			},
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.10.0.0/16",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.96.0.0/11",
				ServiceClusterIPRange: "100.64.0.0/13",
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "subnet1", Type: kops.SubnetTypePublic, CIDR: "10.10.10.0/24"},
				},
			},
			EtcdClusters: []kops.EtcdClusterSpec{
				{
					Name: "main",
					Members: []kops.EtcdMemberSpec{
						{Name: "us-test-1a", InstanceGroup: new("master-us-test-1a")},
					},
				},
			},
		}
		errs := validateClusterSpec(clusterSpec, &kops.Cluster{Spec: *clusterSpec}, field.NewPath("spec"), true)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_Karpenter_CloudProvider(t *testing.T) {
	grid := []struct {
		CloudProvider  kops.CloudProviderSpec
		ExpectedErrors []string
	}{
		{
			CloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
		},
		{
			CloudProvider:  kops.CloudProviderSpec{Hetzner: &kops.HetznerSpec{}},
			ExpectedErrors: []string{"Forbidden::spec.karpenter.enabled"},
		},
	}
	for _, g := range grid {
		clusterSpec := &kops.ClusterSpec{
			KubernetesVersion: "1.35.0",
			CloudProvider:     g.CloudProvider,
			Karpenter:         &kops.KarpenterConfig{Enabled: true},
			Networking: kops.NetworkingSpec{
				NetworkCIDR:           "10.10.0.0/16",
				NonMasqueradeCIDR:     "100.64.0.0/10",
				PodCIDR:               "100.96.0.0/11",
				ServiceClusterIPRange: "100.64.0.0/13",
				Subnets: []kops.ClusterSubnetSpec{
					{Name: "subnet1", Type: kops.SubnetTypePublic, CIDR: "10.10.10.0/24"},
				},
			},
			EtcdClusters: []kops.EtcdClusterSpec{
				{
					Name: "main",
					Members: []kops.EtcdMemberSpec{
						{Name: "us-test-1a", InstanceGroup: new("master-us-test-1a")},
					},
				},
			},
		}
		errs := validateClusterSpec(clusterSpec, &kops.Cluster{Spec: *clusterSpec}, field.NewPath("spec"), true)
		testErrors(t, g.CloudProvider, errs, g.ExpectedErrors)
	}
}

type caliInput struct {
	Cluster *kops.ClusterSpec
	Calico  *kops.CalicoNetworkingSpec
}

func Test_Validate_Calico(t *testing.T) {
	grid := []struct {
		Description    string
		Input          caliInput
		ExpectedErrors []string
	}{
		{
			Description: "empty specs",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{},
			},
		},
		{
			Description: "positive Typha replica count",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					TyphaReplicas: 3,
				},
			},
		},
		{
			Description: "negative Typha replica count",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					TyphaReplicas: -1,
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.typhaReplicas"},
		},
		{
			Description: "with etcd version",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{},
			},
		},
		{
			Description: "IPv4 autodetection method",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "first-found",
				},
			},
		},
		{
			Description: "IPv6 autodetection method",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv6AutoDetectionMethod: "first-found",
				},
			},
		},
		{
			Description: "IPv4 autodetection method with parameter",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "can-reach=8.8.8.8",
				},
			},
		},
		{
			Description: "IPv6 autodetection method with parameter",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv6AutoDetectionMethod: "can-reach=2001:4860:4860::8888",
				},
			},
		},
		{
			Description: "invalid IPv4 autodetection method",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "bogus",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv4AutoDetectionMethod"},
		},
		{
			Description: "invalid IPv6 autodetection method",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv6AutoDetectionMethod: "bogus",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv6AutoDetectionMethod"},
		},
		{
			Description: "invalid IPv6 autodetection method missing parameter",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv6AutoDetectionMethod: "interface=",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv6AutoDetectionMethod"},
		},
		{
			Description: "IPv4 autodetection method with parameter list",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "interface=en.*,eth0",
				},
			},
		},
		{
			Description: "IPv6 autodetection method with parameter list",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv6AutoDetectionMethod: "skip-interface=en.*,eth0",
				},
			},
		},
		{
			Description: "invalid IPv4 autodetection method parameter (parenthesis)",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "interface=(,en1",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv4AutoDetectionMethod"},
		},
		{
			Description: "invalid IPv4 autodetection method parameter (equals)",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "interface=foo=bar",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv4AutoDetectionMethod"},
		},
		{
			Description: "invalid IPv4 autodetection method parameter with no name",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPv4AutoDetectionMethod: "=en0,eth.*",
				},
			},
			ExpectedErrors: []string{"Invalid value::calico.ipv4AutoDetectionMethod"},
		},
		{
			Description: "AWS source/destination checks off",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{},
				Calico: &kops.CalicoNetworkingSpec{
					AWSSrcDstCheck: "off",
				},
			},
			ExpectedErrors: []string{"Unsupported value::calico.awsSrcDstCheck"},
		},
		{
			Description: "AWS source/destination checks enabled",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{},
				Calico: &kops.CalicoNetworkingSpec{
					AWSSrcDstCheck: "Enable",
				},
			},
		},
		{
			Description: "AWS source/destination checks disabled",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{},
				Calico: &kops.CalicoNetworkingSpec{
					AWSSrcDstCheck: "Disable",
				},
			},
		},
		{
			Description: "AWS source/destination checks left as is",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{},
				Calico: &kops.CalicoNetworkingSpec{
					AWSSrcDstCheck: "DoNothing",
				},
			},
		},
		{
			Description: "encapsulation none with IPv4",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "none",
				},
			},
			ExpectedErrors: []string{"Forbidden::calico.encapsulationMode"},
		},
		{
			Description: "encapsulation mode IPIP for IPv6",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "::/0",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "ipip",
				},
			},
			ExpectedErrors: []string{"Forbidden::calico.encapsulationMode"},
		},
		{
			Description: "encapsulation mode VXLAN for IPv6",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "::/0",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "vxlan",
				},
			},
			ExpectedErrors: []string{"Forbidden::calico.encapsulationMode"},
		},
		{
			Description: "unknown Calico IPIP mode",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPIPMode: "unknown",
				},
			},
			ExpectedErrors: []string{"Unsupported value::calico.ipipMode"},
		},
		// You can't use per-IPPool IP-in-IP encapsulation unless you're using the "ipip"
		// encapsulation mode.
		{
			Description: "Calico IPIP encapsulation mode (implicit) with IPIP IPPool mode (always)",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPIPMode: "Always",
				},
			},
		},
		{
			Description: "Calico IPIP encapsulation mode (implicit) with IPIP IPPool mode (cross-subnet)",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPIPMode: "CrossSubnet",
				},
			},
		},
		{
			Description: "Calico IPIP encapsulation mode (implicit) with IPIP IPPool mode (never)",
			Input: caliInput{
				Calico: &kops.CalicoNetworkingSpec{
					IPIPMode: "Never",
				},
			},
		},
		{
			Description: "Calico IPIP encapsulation mode (explicit) with IPIP IPPool mode (always)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "ipip",
					IPIPMode:          "Always",
				},
			},
		},
		{
			Description: "Calico IPIP encapsulation mode (explicit) with IPIP IPPool mode (cross-subnet)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "ipip",
					IPIPMode:          "CrossSubnet",
				},
			},
		},
		{
			Description: "Calico IPIP encapsulation mode (explicit) with IPIP IPPool mode (never)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "ipip",
					IPIPMode:          "Never",
				},
			},
		},
		{
			Description: "Calico VXLAN encapsulation mode with IPIP IPPool mode",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "vxlan",
					IPIPMode:          "Always",
				},
			},
			ExpectedErrors: []string{`Forbidden::calico.ipipMode`},
		},
		{
			Description: "Calico VXLAN encapsulation mode with IPIP IPPool mode (always)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "vxlan",
					IPIPMode:          "Always",
				},
			},
			ExpectedErrors: []string{`Forbidden::calico.ipipMode`},
		},
		{
			Description: "Calico VXLAN encapsulation mode with IPIP IPPool mode (cross-subnet)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "vxlan",
					IPIPMode:          "CrossSubnet",
				},
			},
			ExpectedErrors: []string{`Forbidden::calico.ipipMode`},
		},
		{
			Description: "Calico VXLAN encapsulation mode with IPIP IPPool mode (never)",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "100.64.0.0/10",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "vxlan",
					IPIPMode:          "Never",
				},
			},
		},
		{
			Description: "Calico IPv6 without encapsulation",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: "::/0",
					},
				},
				Calico: &kops.CalicoNetworkingSpec{
					EncapsulationMode: "none",
					IPIPMode:          "Never",
					VXLANMode:         "Never",
				},
			},
		},
		{
			Description: "Calico BPF with kube-proxy explicitly disabled",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					KubeProxy: &kops.KubeProxyConfig{Enabled: new(false)},
				},
				Calico: &kops.CalicoNetworkingSpec{BPFEnabled: true},
			},
		},
		{
			Description: "Calico BPF with kube-proxy implicitly enabled",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					KubeProxy: &kops.KubeProxyConfig{},
				},
				Calico: &kops.CalicoNetworkingSpec{BPFEnabled: true},
			},
			ExpectedErrors: []string{"Forbidden::spec.kubeProxy.enabled"},
		},
		{
			Description: "Calico BPF with kube-proxy explicitly enabled",
			Input: caliInput{
				Cluster: &kops.ClusterSpec{
					KubeProxy: &kops.KubeProxyConfig{Enabled: new(true)},
				},
				Calico: &kops.CalicoNetworkingSpec{BPFEnabled: true},
			},
			ExpectedErrors: []string{"Forbidden::spec.kubeProxy.enabled"},
		},
	}
	rootFieldPath := field.NewPath("calico")
	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			errs := validateNetworkingCalico(g.Input.Cluster, g.Input.Calico, rootFieldPath)
			testErrors(t, g.Input, errs, g.ExpectedErrors)
		})
	}
}

func Test_Validate_Cilium(t *testing.T) {
	grid := []struct {
		Cilium         kops.CiliumNetworkingSpec
		Spec           kops.ClusterSpec
		ExpectedErrors []string
	}{
		{
			Cilium: kops.CiliumNetworkingSpec{},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				IPAM: "crd",
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				IPAM: "eni",
			},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				ClusterID: 253,
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Masquerade: new(true),
				IPAM:       "eni",
			},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				IPAM: "foo",
			},
			ExpectedErrors: []string{"Unsupported value::cilium.ipam"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Masquerade: new(false),
				IPAM:       "eni",
			},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				EnableL7Proxy:        new(true),
				InstallIptablesRules: new(false),
			},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::cilium.enableL7Proxy"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				IPAM: "eni",
			},
			Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					GCE: &kops.GCESpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::cilium.ipam"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				IdentityAllocationMode: "kvstore",
			},
			ExpectedErrors: []string{"Forbidden::cilium.identityAllocationMode"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.0.0",
			},
			Spec: kops.ClusterSpec{
				KubernetesVersion: "1.35.0",
			},
			ExpectedErrors: []string{"Invalid value::cilium.version"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "1.7.0",
			},
			ExpectedErrors: []string{"Invalid value::cilium.version"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.8.0",
				Hubble: &kops.HubbleSpec{
					Enabled: new(true),
				},
			},
			ExpectedErrors: []string{"Forbidden::cilium.hubble.enabled"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.18.0",
				Ingress: &kops.CiliumIngressSpec{
					Enabled:                 new(true),
					DefaultLoadBalancerMode: "bad-value",
				},
			},
			ExpectedErrors: []string{"Unsupported value::cilium.ingress.defaultLoadBalancerMode"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.18.0",
				Ingress: &kops.CiliumIngressSpec{
					Enabled:                 new(true),
					DefaultLoadBalancerMode: "dedicated",
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.18.0",
				GatewayAPI: &kops.CiliumGatewayAPISpec{
					Enabled:           new(true),
					EnableSecretsSync: new(true),
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				Version: "v1.18.0",
				Hubble: &kops.HubbleSpec{
					Enabled: new(true),
				},
			},
			Spec: kops.ClusterSpec{
				CertManager: &kops.CertManagerConfig{
					Enabled: new(true),
				},
			},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				BPFLBSock:           false,
				BPFLBSockHostNSOnly: true,
			},
			ExpectedErrors: []string{"Forbidden::cilium.bpfLBSockHostNSOnly"},
		},
		{
			Cilium: kops.CiliumNetworkingSpec{
				BPFLBSock:           true,
				BPFLBSockHostNSOnly: true,
			},
		},
	}
	for _, g := range grid {
		g.Spec.Networking.Cilium = &g.Cilium
		if g.Spec.KubernetesVersion == "" {
			g.Spec.KubernetesVersion = "1.17.0"
		}
		cluster := &kops.Cluster{
			Spec: g.Spec,
		}
		errs := validateNetworkingCilium(cluster, g.Spec.Networking.Cilium, field.NewPath("cilium"))
		testErrors(t, g.Spec, errs, g.ExpectedErrors)
	}
}

func Test_Validate_RollingUpdate(t *testing.T) {
	grid := []struct {
		Input          kops.RollingUpdate
		OnMasterIG     bool
		ExpectedErrors []string
	}{
		{
			Input: kops.RollingUpdate{},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromInt(0)),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromString("0%")),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromString("nope")),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxUnavailable"},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromInt(-1)),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxUnavailable"},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromString("-1%")),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxUnavailable"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(0)),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("0%")),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(1)),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("1%")),
			},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("nope")),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(-1)),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("-1%")),
			},
			ExpectedErrors: []string{"Invalid value::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(0)),
			},
			OnMasterIG: true,
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("0%")),
			},
			OnMasterIG: true,
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(1)),
			},
			OnMasterIG:     true,
			ExpectedErrors: []string{"Forbidden::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("1%")),
			},
			OnMasterIG:     true,
			ExpectedErrors: []string{"Forbidden::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("nope")),
			},
			OnMasterIG:     true,
			ExpectedErrors: []string{"Invalid value::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromInt(-1)),
			},
			OnMasterIG:     true,
			ExpectedErrors: []string{"Forbidden::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxSurge: intStr(intstr.FromString("-1%")),
			},
			OnMasterIG:     true,
			ExpectedErrors: []string{"Forbidden::testField.maxSurge"},
		},
		{
			Input: kops.RollingUpdate{
				MaxUnavailable: intStr(intstr.FromInt(0)),
				MaxSurge:       intStr(intstr.FromInt(0)),
			},
			ExpectedErrors: []string{"Forbidden::testField.maxSurge"},
		},
	}
	for _, g := range grid {
		errs := validateRollingUpdate(&g.Input, field.NewPath("testField"), g.OnMasterIG)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func intStr(i intstr.IntOrString) *intstr.IntOrString {
	return &i
}

func Test_Validate_NodeLocalDNS(t *testing.T) {
	grid := []struct {
		Input          kops.ClusterSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.ClusterSpec{
				KubeProxy: &kops.KubeProxyConfig{
					ProxyMode: "iptables",
				},
				KubeDNS: &kops.KubeDNSConfig{
					Provider: "CoreDNS",
					NodeLocalDNS: &kops.NodeLocalDNSConfig{
						Enabled: new(true),
					},
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Kubelet: &kops.KubeletConfigSpec{
					ClusterDNS: "100.64.0.10",
				},
				KubeProxy: &kops.KubeProxyConfig{
					ProxyMode: "ipvs",
				},
				KubeDNS: &kops.KubeDNSConfig{
					Provider: "CoreDNS",
					NodeLocalDNS: &kops.NodeLocalDNSConfig{
						Enabled: new(true),
					},
				},
			},
			ExpectedErrors: []string{"Forbidden::spec.kubelet.clusterDNS"},
		},
		{
			Input: kops.ClusterSpec{
				Kubelet: &kops.KubeletConfigSpec{
					ClusterDNS: "100.64.0.10",
				},
				KubeProxy: &kops.KubeProxyConfig{
					ProxyMode: "ipvs",
				},
				KubeDNS: &kops.KubeDNSConfig{
					Provider: "CoreDNS",
					NodeLocalDNS: &kops.NodeLocalDNSConfig{
						Enabled: new(true),
					},
				},
				Networking: kops.NetworkingSpec{
					Cilium: &kops.CiliumNetworkingSpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::spec.kubelet.clusterDNS"},
		},
		{
			Input: kops.ClusterSpec{
				Kubelet: &kops.KubeletConfigSpec{
					ClusterDNS: "169.254.20.10",
				},
				KubeProxy: &kops.KubeProxyConfig{
					ProxyMode: "iptables",
				},
				KubeDNS: &kops.KubeDNSConfig{
					Provider: "CoreDNS",
					NodeLocalDNS: &kops.NodeLocalDNSConfig{
						Enabled: new(true),
						LocalIP: "169.254.20.10",
					},
				},
				Networking: kops.NetworkingSpec{
					Cilium: &kops.CiliumNetworkingSpec{},
				},
			},
			ExpectedErrors: []string{},
		},
	}

	for _, g := range grid {
		errs := validateNodeLocalDNS(&g.Input, field.NewPath("spec"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_CloudConfiguration(t *testing.T) {
	grid := []struct {
		Description    string
		Input          kops.CloudConfiguration
		CloudProvider  kops.CloudProviderSpec
		ExpectedErrors []string
	}{
		{
			Description: "neither",
			Input:       kops.CloudConfiguration{},
		},
		{
			Description: "all false",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(false),
			},
		},
		{
			Description: "all true",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(true),
			},
		},
		{
			Description: "os false",
			Input:       kops.CloudConfiguration{},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(false),
					},
				},
			},
		},
		{
			Description: "os true",
			Input:       kops.CloudConfiguration{},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(true),
					},
				},
			},
		},
		{
			Description: "all false, os false",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(false),
			},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(false),
					},
				},
			},
		},
		{
			Description: "all false, os true",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(false),
			},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(true),
					},
				},
			},
			ExpectedErrors: []string{"Forbidden::cloudConfig.manageStorageClasses"},
		},
		{
			Description: "all true, os false",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(true),
			},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(false),
					},
				},
			},
			ExpectedErrors: []string{"Forbidden::cloudConfig.manageStorageClasses"},
		},
		{
			Description: "all true, os true",
			Input: kops.CloudConfiguration{
				ManageStorageClasses: new(true),
			},
			CloudProvider: kops.CloudProviderSpec{
				Openstack: &kops.OpenstackSpec{
					BlockStorage: &kops.OpenstackBlockStorageConfig{
						CreateStorageClass: new(true),
					},
				},
			},
		},
	}

	for _, g := range grid {
		fldPath := field.NewPath("cloudConfig")
		t.Run(g.Description, func(t *testing.T) {
			spec := &kops.ClusterSpec{
				CloudProvider: g.CloudProvider,
			}
			errs := validateCloudConfiguration(&g.Input, spec, fldPath)
			testErrors(t, g.Input, errs, g.ExpectedErrors)
		})
	}
}

func TestValidateSAExternalPermissions(t *testing.T) {
	grid := []struct {
		Description    string
		Input          []kops.ServiceAccountExternalPermission
		ExpectedErrors []string
	}{
		{
			Description: "Duplicate SA",
			Input: []kops.ServiceAccountExternalPermission{
				{
					Name:      "MySA",
					Namespace: "MyNS",
					AWS: &kops.AWSPermission{
						PolicyARNs: []string{"-"},
					},
				},
				{
					Name:      "MySA",
					Namespace: "MyNS",
					AWS: &kops.AWSPermission{
						PolicyARNs: []string{"-"},
					},
				},
			},
			ExpectedErrors: []string{"Duplicate value::iam.serviceAccountExternalPermissions[MyNS/MySA]"},
		},
		{
			Description: "Missing permissions",
			Input: []kops.ServiceAccountExternalPermission{
				{
					Name:      "MySA",
					Namespace: "MyNS",
				},
			},
			ExpectedErrors: []string{"Required value::iam.serviceAccountExternalPermissions[MyNS/MySA].aws"},
		},
		{
			Description: "Setting both arn and inline",
			Input: []kops.ServiceAccountExternalPermission{
				{
					Name:      "MySA",
					Namespace: "MyNS",
					AWS: &kops.AWSPermission{
						PolicyARNs:   []string{"-"},
						InlinePolicy: "-",
					},
				},
			},
			ExpectedErrors: []string{"Forbidden::iam.serviceAccountExternalPermissions[MyNS/MySA].aws"},
		},
		{
			Description: "Empty SA name",
			Input: []kops.ServiceAccountExternalPermission{
				{
					Namespace: "MyNS",
					AWS: &kops.AWSPermission{
						PolicyARNs:   []string{"-"},
						InlinePolicy: "-",
					},
				},
			},
			ExpectedErrors: []string{"Required value::iam.serviceAccountExternalPermissions[MyNS/].name"},
		},
		{
			Description: "Empty SA namespace",
			Input: []kops.ServiceAccountExternalPermission{
				{
					Name: "MySA",
					AWS: &kops.AWSPermission{
						PolicyARNs:   []string{"-"},
						InlinePolicy: "-",
					},
				},
			},
			ExpectedErrors: []string{"Required value::iam.serviceAccountExternalPermissions[/MySA].namespace"},
		},
	}

	for _, g := range grid {
		fldPath := field.NewPath("iam.serviceAccountExternalPermissions")
		t.Run(g.Description, func(t *testing.T) {
			errs := validateSAExternalPermissions(g.Input, fldPath)
			testErrors(t, g.Input, errs, g.ExpectedErrors)
		})
	}
}

func Test_Validate_Nvidia_Cluster(t *testing.T) {
	grid := []struct {
		Input          kops.ClusterSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::containerd.nvidiaGPU"},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					GCE: &kops.GCESpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::containerd.nvidiaGPU"},
		},
	}
	for _, g := range grid {
		cluster := &kops.Cluster{}
		cluster.Spec = g.Input
		errs := validateNvidiaConfig(cluster, g.Input.Containerd.NvidiaGPU, field.NewPath("containerd", "nvidiaGPU"), true)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_Nvidia_Ig(t *testing.T) {
	grid := []struct {
		Input          kops.ClusterSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					AWS: &kops.AWSSpec{},
				},
			},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
			},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NvidiaGPU: &kops.NvidiaGPUConfig{
						Enabled: new(true),
					},
				},
				CloudProvider: kops.CloudProviderSpec{
					GCE: &kops.GCESpec{},
				},
			},
			ExpectedErrors: []string{"Forbidden::containerd.nvidiaGPU"},
		},
	}
	for _, g := range grid {
		cluster := &kops.Cluster{}
		cluster.Spec = g.Input
		errs := validateNvidiaConfig(cluster, g.Input.Containerd.NvidiaGPU, field.NewPath("containerd", "nvidiaGPU"), false)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func Test_Validate_GVisor(t *testing.T) {
	grid := []struct {
		name            string
		inClusterConfig bool
		enabled         *bool
		platform        string
		expectedErrors  []string
	}{
		{
			name:            "enabled in cluster config",
			inClusterConfig: true,
			enabled:         new(true),
			expectedErrors:  []string{"Forbidden::containerd.gvisor"},
		},
		{
			name:            "disabled in cluster config",
			inClusterConfig: true,
			enabled:         new(false),
			expectedErrors:  []string{"Forbidden::containerd.gvisor"},
		},
		{
			name:    "enabled in instance group config",
			enabled: new(true),
		},
		{
			name:     "systrap platform",
			enabled:  new(true),
			platform: "systrap",
		},
		{
			name:     "kvm platform",
			enabled:  new(true),
			platform: "kvm",
		},
		{
			name:           "invalid platform",
			enabled:        new(true),
			platform:       "bogus",
			expectedErrors: []string{"Unsupported value::containerd.gvisor.platform"},
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{
				GVisor: &kops.GVisorConfig{
					Enabled:  g.enabled,
					Platform: g.platform,
				},
			}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), g.inClusterConfig)
			testErrors(t, g.name, errs, g.expectedErrors)
		})
	}
}

func Test_Validate_Kata(t *testing.T) {
	grid := []struct {
		name            string
		inClusterConfig bool
		kata            *kops.KataConfig
		expectedErrors  []string
	}{
		{
			name:            "enabled in cluster config",
			inClusterConfig: true,
			kata:            &kops.KataConfig{Enabled: new(true)},
			expectedErrors:  []string{"Forbidden::containerd.kata"},
		},
		{
			name: "enabled in instance group config",
			kata: &kops.KataConfig{Enabled: new(true)},
		},
		{
			name: "clh hypervisor with explicit version",
			kata: &kops.KataConfig{Enabled: new(true), Version: new("4.4.0"), Hypervisor: "clh"},
		},
		{
			name: "qemu hypervisor",
			kata: &kops.KataConfig{Enabled: new(true), Hypervisor: "qemu"},
		},
		{
			name:           "invalid hypervisor",
			kata:           &kops.KataConfig{Enabled: new(true), Hypervisor: "bogus"},
			expectedErrors: []string{"Unsupported value::containerd.kata.hypervisor"},
		},
		{
			name:           "invalid version",
			kata:           &kops.KataConfig{Enabled: new(true), Version: new("not-a-version")},
			expectedErrors: []string{"Invalid value::containerd.kata.version"},
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{Kata: g.kata}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), g.inClusterConfig)
			testErrors(t, g.name, errs, g.expectedErrors)
		})
	}
}

func Test_Validate_ContainerdVersion(t *testing.T) {
	grid := []struct {
		version        string
		expectedErrors []string
	}{
		{
			version:        "not-a-semver",
			expectedErrors: []string{"Invalid value::containerd.version"},
		},
		{
			version:        "1.7.32",
			expectedErrors: []string{"Invalid value::containerd.version"},
		},
		{
			version:        "2.0.7",
			expectedErrors: []string{"Invalid value::containerd.version"},
		},
		{
			version: "2.1.0",
		},
		{
			version: "2.3.4",
		},
	}
	for _, g := range grid {
		t.Run(g.version, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{
				Version: &g.version,
			}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), true)
			testErrors(t, g.version, errs, g.expectedErrors)
		})
	}
}

func Test_Validate_RuncVersion(t *testing.T) {
	grid := []struct {
		version        string
		expectedErrors []string
	}{
		{
			version:        "not-a-semver",
			expectedErrors: []string{"Invalid value::containerd.runc.version"},
		},
		{
			version:        "1.1.15",
			expectedErrors: []string{"Invalid value::containerd.runc.version"},
		},
		{
			version:        "1.2.9",
			expectedErrors: []string{"Invalid value::containerd.runc.version"},
		},
		{
			version: "1.3.0",
		},
		{
			version: "1.4.3",
		},
	}
	for _, g := range grid {
		t.Run(g.version, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{
				Runc: &kops.Runc{
					Version: &g.version,
				},
			}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), true)
			testErrors(t, g.version, errs, g.expectedErrors)
		})
	}
}

func Test_Validate_ContainerdEnv(t *testing.T) {
	grid := []struct {
		name           string
		env            []kops.EnvVar
		expectedErrors []string
	}{
		{
			name: "valid",
			env: []kops.EnvVar{
				{Name: "CNI_LOG_FILE", Value: "/var/log/cni.log"},
				{Name: "_private", Value: `quotes " and $dollars`},
				{Name: "EMPTY"},
			},
		},
		{
			name:           "empty name",
			env:            []kops.EnvVar{{Value: "x"}},
			expectedErrors: []string{"Invalid value::containerd.env[0].name"},
		},
		{
			name:           "leading digit",
			env:            []kops.EnvVar{{Name: "1VAR"}},
			expectedErrors: []string{"Invalid value::containerd.env[0].name"},
		},
		{
			name:           "dash",
			env:            []kops.EnvVar{{Name: "MY-VAR"}},
			expectedErrors: []string{"Invalid value::containerd.env[0].name"},
		},
		{
			name:           "equals sign",
			env:            []kops.EnvVar{{Name: "A=B"}},
			expectedErrors: []string{"Invalid value::containerd.env[0].name"},
		},
		{
			name:           "duplicate",
			env:            []kops.EnvVar{{Name: "A", Value: "1"}, {Name: "B"}, {Name: "A", Value: "2"}},
			expectedErrors: []string{"Duplicate value::containerd.env[2].name"},
		},
		{
			name:           "reserved",
			env:            []kops.EnvVar{{Name: "CONTAINERD_OPTS", Value: "--log-level=debug"}},
			expectedErrors: []string{"Forbidden::containerd.env[0].name"},
		},
	}
	for _, g := range grid {
		t.Run(g.name, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{
				Env: g.env,
			}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), true)
			testErrors(t, g.name, errs, g.expectedErrors)
			if len(errs) != len(g.expectedErrors) {
				t.Errorf("expected %d errors, got %v", len(g.expectedErrors), errs)
			}
		})
	}
}

func Test_Validate_ContainerdRegistryMirrors(t *testing.T) {
	grid := []struct {
		endpoint string
		// expectedDetail is a substring of the error detail; empty means valid.
		expectedDetail string
	}{
		// Valid endpoints.
		{endpoint: "mirror.example.com"},
		{endpoint: "10.0.0.5"},
		{endpoint: "10.0.0.5:5000"},
		{endpoint: "[2001:db8::5]:5000"},
		{endpoint: "mirror.example.com:5000/v2/docker-hub"},
		{endpoint: "https://mirror.example.com"},
		{endpoint: "http://mirror.example.com:5000"},
		{endpoint: "https://123456789012.dkr.ecr.us-east-1.amazonaws.com/v2/docker-hub"},
		{endpoint: "http://localhost:5000"},
		{endpoint: "https://127.0.0.1:5000"},
		{endpoint: "http://[::1]:5000"},
		// Only lowercase "http" and "https" schemes are accepted.
		{endpoint: "HTTPS://mirror.example.com", expectedDetail: `scheme must be lowercase "http" or "https"`},
		{endpoint: "Http://mirror.example.com", expectedDetail: `scheme must be lowercase "http" or "https"`},
		{endpoint: "httpS://mirror.example.com", expectedDetail: `scheme must be lowercase "http" or "https"`},
		{endpoint: "httpx://mirror.example.com", expectedDetail: `scheme must be lowercase "http" or "https"`},
		{endpoint: "oci://mirror.example.com", expectedDetail: `scheme must be lowercase "http" or "https"`},
		// containerd cannot parse these.
		{endpoint: "mirror.example.com:port", expectedDetail: "containerd cannot parse this endpoint"},
		{endpoint: "http://HostIP:Port", expectedDetail: "containerd cannot parse this endpoint"},
		{endpoint: " mirror.example.com", expectedDetail: "containerd cannot parse this endpoint"},
		// No host is left after containerd's normalization.
		{endpoint: "", expectedDetail: "must include a host"},
		{endpoint: "https://", expectedDetail: "must include a host"},
		{endpoint: "http-cache.example.com", expectedDetail: "must include a host"},
		{endpoint: "http-cache.example.com:5000", expectedDetail: "must include a host"},
		// Loopback endpoints need an explicit scheme.
		{endpoint: "localhost", expectedDetail: `must start with "http://" for a plain HTTP registry`},
		{endpoint: "localhost:5000", expectedDetail: `must start with "http://" for a plain HTTP registry`},
		{endpoint: "127.0.0.1:5000", expectedDetail: `must start with "http://" for a plain HTTP registry`},
		{endpoint: "[::1]:5000", expectedDetail: `must start with "http://" for a plain HTTP registry`},
	}
	for _, g := range grid {
		t.Run(g.endpoint, func(t *testing.T) {
			containerd := &kops.ContainerdConfig{
				RegistryMirrors: map[string][]string{"docker.io": {g.endpoint}},
			}
			errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), true)
			if g.expectedDetail == "" {
				testErrors(t, g.endpoint, errs, nil)
				return
			}
			testErrors(t, g.endpoint, errs, []string{"Invalid value::containerd.registryMirrors[docker.io][0]"})
			if len(errs) != 1 || !strings.Contains(errs[0].Detail, g.expectedDetail) {
				t.Errorf("expected a single error containing %q, got %v", g.expectedDetail, errs)
			}
		})
	}
}

func Test_Validate_ContainerdRegistryMirrorDuplicates(t *testing.T) {
	grid := []struct {
		endpoints      []string
		expectedErrors []string
	}{
		{
			endpoints:      []string{"https://mirror.example.com", "https://mirror.example.com"},
			expectedErrors: []string{"Duplicate value::containerd.registryMirrors[docker.io][1]"},
		},
		{
			endpoints:      []string{"https://mirror.example.com", "https://backup.example.com", "https://mirror.example.com"},
			expectedErrors: []string{"Duplicate value::containerd.registryMirrors[docker.io][2]"},
		},
		{
			// Different keys for the same host are not duplicates.
			endpoints: []string{"mirror.example.com", "https://mirror.example.com", "https://mirror.example.com/"},
		},
	}
	for _, g := range grid {
		containerd := &kops.ContainerdConfig{
			RegistryMirrors: map[string][]string{"docker.io": g.endpoints},
		}
		errs := validateContainerdConfig(&kops.Cluster{}, containerd, field.NewPath("containerd"), true)
		testErrors(t, g.endpoints, errs, g.expectedErrors)
		if len(errs) != len(g.expectedErrors) {
			t.Errorf("expected %d errors for %q, got %v", len(g.expectedErrors), g.endpoints, errs)
		}
	}
}

func Test_Validate_NriConfig(t *testing.T) {
	unsupportedContainerdVersion := "1.6.0"
	supportedContainerdVersion := "1.7.0"
	grid := []struct {
		Input          kops.ClusterSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled: new(true),
					},
					Version: &unsupportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{"Forbidden::containerd.nri"},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI:     &kops.NRIConfig{},
					Version: &unsupportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled: nil,
					},
					Version: &unsupportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled: new(false),
					},
					Version: &unsupportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled: new(true),
					},
					Version: &supportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled:                   new(true),
						PluginRequestTimeout:      &metav1.Duration{Duration: 2 * time.Second},
						PluginRegistrationTimeout: &metav1.Duration{Duration: 5 * time.Second},
					},
					Version: &supportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled:              new(true),
						PluginRequestTimeout: &metav1.Duration{Duration: -1 * time.Second},
					},
					Version: &supportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{"Invalid value::containerd.nri.pluginRequestTimeout"},
		},
		{
			Input: kops.ClusterSpec{
				Containerd: &kops.ContainerdConfig{
					NRI: &kops.NRIConfig{
						Enabled:                   new(true),
						PluginRegistrationTimeout: &metav1.Duration{},
					},
					Version: &supportedContainerdVersion,
				},
			},
			ExpectedErrors: []string{"Invalid value::containerd.nri.pluginRegistrationTimeout"},
		},
	}
	for _, g := range grid {
		errs := validateNriConfig(g.Input.Containerd, field.NewPath("containerd", "nri"))
		testErrors(t, g.Input.Containerd, errs, g.ExpectedErrors)
	}
}

func TestValidateNetworkingKubeRouter(t *testing.T) {
	_, serviceClusterIPRange, err := net.ParseCIDR("100.64.0.0/13")
	if err != nil {
		t.Fatalf("parsing serviceClusterIPRange: %v", err)
	}

	// Detail is asserted on every case, so this doubles as a record of what the user
	// actually reads back from kops create/replace/update cluster.
	grid := []struct {
		Description   string
		KubeProxy     *kops.KubeProxyConfig
		NonMasquerade string
		KubeRouter    kops.KuberouterNetworkingSpec
		Expected      []*field.Error
	}{
		{
			Description: "no ranges configured",
			KubeRouter:  kops.KuberouterNetworkingSpec{},
		},
		{
			Description: "valid external and loadBalancer ranges",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges:     []string{"192.0.2.0/24", "203.0.113.0/24"},
				LoadBalancerIPRanges: []string{"198.51.100.0/24"},
			},
		},
		{
			Description: "unparseable external range",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"not-a-cidr"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: "Could not be parsed as a CIDR",
			}},
		},
		{
			Description: "octet above 255",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"192.0.300.0/24"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: "Could not be parsed as a CIDR",
			}},
		},
		{
			Description: "prefix length above 32 on an IPv4 range",
			KubeRouter: kops.KuberouterNetworkingSpec{
				LoadBalancerIPRanges: []string{"192.0.2.0/64"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.loadBalancerIPRanges[0]",
				Detail: "Could not be parsed as a CIDR",
			}},
		},
		{
			// net.ParseCIDR folds this into plain 192.0.2.0/24, but we forward the string
			// verbatim to kube-router, so we reject rather than silently accept it
			Description: "IPv4-mapped IPv6 range",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"::ffff:192.0.2.0/120"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: `IPv4-mapped IPv6 ranges are ambiguous (did you mean "192.0.2.0/24")`,
			}},
		},
		{
			Description: "IPv4-mapped IPv6 range with an IPv6-scale prefix",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"::ffff:192.0.2.0/24"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: "IPv4-mapped IPv6 ranges are ambiguous, use plain IPv4 notation",
			}},
		},
		{
			// Genuine IPv6 that merely spells its low bits in dotted quad, so it is a
			// family mismatch rather than the ambiguous mapped notation above
			Description: "IPv6 range with an embedded IPv4 suffix",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"2001:db8::192.0.2.0/64"},
			},
			Expected: []*field.Error{
				{
					Type:   field.ErrorTypeInvalid,
					Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
					Detail: `Network contains bits outside prefix (did you mean "2001:db8::/64")`,
				},
				{
					Type:   field.ErrorTypeForbidden,
					Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
					Detail: `"2001:db8::192.0.2.0/64" is an IPv6 range, but this is an IPv4 cluster`,
				},
			},
		},
		{
			Description: "bare IP without a prefix length",
			KubeRouter: kops.KuberouterNetworkingSpec{
				LoadBalancerIPRanges: []string{"192.0.2.1"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.loadBalancerIPRanges[0]",
				Detail: `Could not be parsed as a CIDR (did you mean "192.0.2.1/32")`,
			}},
		},
		{
			Description: "host bits set outside the prefix",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"192.0.2.1/24"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeInvalid,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: `Network contains bits outside prefix (did you mean "192.0.2.0/24")`,
			}},
		},
		{
			Description: "external range overlapping serviceClusterIPRange",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"100.64.1.0/24"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: `"100.64.1.0/24" must not overlap serviceClusterIPRange "100.64.0.0/13"`,
			}},
		},
		{
			Description: "loadBalancer range overlapping serviceClusterIPRange",
			KubeRouter: kops.KuberouterNetworkingSpec{
				LoadBalancerIPRanges: []string{"100.64.0.0/16"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.networking.kubeRouter.loadBalancerIPRanges[0]",
				Detail: `"100.64.0.0/16" must not overlap serviceClusterIPRange "100.64.0.0/13"`,
			}},
		},
		{
			Description: "IPv6 range on an IPv4 cluster",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"2001:db8::/64"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
				Detail: `"2001:db8::/64" is an IPv6 range, but this is an IPv4 cluster`,
			}},
		},
		{
			Description: "only the second range is bad",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"192.0.2.0/24", "100.64.2.0/24"},
			},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.networking.kubeRouter.externalIPRanges[1]",
				Detail: `"100.64.2.0/24" must not overlap serviceClusterIPRange "100.64.0.0/13"`,
			}},
		},
		{
			Description: "kube-proxy left enabled",
			KubeProxy:   &kops.KubeProxyConfig{Enabled: new(true)},
			KubeRouter:  kops.KuberouterNetworkingSpec{},
			// The doubled "spec" is pre-existing: this error anchors at the path root and
			// then re-adds "spec". Cilium's equivalent check has the same quirk.
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.spec.kubeProxy.enabled",
				Detail: "kube-router requires kubeProxy to be disabled",
			}},
		},
		{
			Description:   "IPv6-only cluster is still rejected",
			NonMasquerade: "::/0",
			KubeRouter:    kops.KuberouterNetworkingSpec{},
			Expected: []*field.Error{{
				Type:   field.ErrorTypeForbidden,
				Field:  "spec.networking.kubeRouter",
				Detail: "kube-router does not support IPv6",
			}},
		},
		{
			Description:   "IPv4 range on an IPv6-only cluster",
			NonMasquerade: "::/0",
			KubeRouter: kops.KuberouterNetworkingSpec{
				ExternalIPRanges: []string{"192.0.2.0/24"},
			},
			Expected: []*field.Error{
				{
					Type:   field.ErrorTypeForbidden,
					Field:  "spec.networking.kubeRouter",
					Detail: "kube-router does not support IPv6",
				},
				{
					Type:   field.ErrorTypeForbidden,
					Field:  "spec.networking.kubeRouter.externalIPRanges[0]",
					Detail: `"192.0.2.0/24" is an IPv4 range, but this is an IPv6-only cluster`,
				},
			},
		},
	}

	for _, g := range grid {
		t.Run(g.Description, func(t *testing.T) {
			cluster := &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubeProxy: g.KubeProxy,
					Networking: kops.NetworkingSpec{
						NonMasqueradeCIDR: g.NonMasquerade,
					},
				},
			}
			// Matches how validateNetworking calls us, which matters because the
			// kubeProxy error is anchored at the path root rather than at fldPath
			fldPath := field.NewPath("spec", "networking").Child("kubeRouter")
			errs := validateNetworkingKubeRouter(cluster, &g.KubeRouter, fldPath, serviceClusterIPRange)
			testFieldErrors(t, errs, g.Expected)
		})
	}
}

func newLinodeClusterForNetworkingValidation(networking kops.NetworkingSpec) *kops.Cluster {
	return &kops.Cluster{
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				Linode: &kops.LinodeSpec{},
			},
			Networking: networking,
		},
	}
}

func validLinodeNetworkingSpec() kops.NetworkingSpec {
	return kops.NetworkingSpec{
		NetworkCIDR:           "10.0.0.0/8",
		NonMasqueradeCIDR:     "100.64.0.0/10",
		PodCIDR:               "100.96.0.0/11",
		ServiceClusterIPRange: "100.64.0.0/13",
		Subnets: []kops.ClusterSubnetSpec{
			{
				Name:   "subnet-us-east",
				CIDR:   "10.11.0.0/16",
				Type:   kops.SubnetTypePublic,
				Region: "us-east",
			},
		},
	}
}

func TestValidateNetworkingLinode(t *testing.T) {
	tests := []struct {
		name     string
		network  kops.NetworkingSpec
		expected []*field.Error
	}{
		{
			name:    "accepts private network CIDR",
			network: validLinodeNetworkingSpec(),
		},
		{
			name: "rejects public network CIDR",
			network: func() kops.NetworkingSpec {
				n := validLinodeNetworkingSpec()
				n.NetworkCIDR = "8.8.8.0/24"
				n.Subnets[0].CIDR = "8.8.8.0/25"
				return n
			}(),
			expected: []*field.Error{
				{
					Type:   field.ErrorTypeInvalid,
					Field:  "networking.networkCIDR",
					Detail: "networkCIDR must be within a private IP range",
				},
			},
		},
		{
			name: "rejects networkID with networkCIDR",
			network: func() kops.NetworkingSpec {
				n := validLinodeNetworkingSpec()
				n.NetworkID = "123456"
				return n
			}(),
			expected: []*field.Error{
				{
					Type:   field.ErrorTypeForbidden,
					Field:  "networking.networkCIDR",
					Detail: "Akamai (Linode) doesn't support specifying both NetworkID and NetworkCIDR",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := newLinodeClusterForNetworkingValidation(tt.network)
			errList := validateNetworking(cluster, &cluster.Spec.Networking, field.NewPath("networking"), true, &cloudProviderConstraints{})
			testFieldErrors(t, errList, tt.expected)
		})
	}
}

func TestValidateAzureBlobAccountUniformity(t *testing.T) {
	tests := []struct {
		name     string
		spec     kops.ClusterSpec
		expected []*field.Error
	}{
		{
			name: "all matching azureblob URLs",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base:     "azureblob://kopsstate/state/cluster.example.com",
					Keypairs: "azureblob://kopsstate/state/cluster.example.com/pki",
					Secrets:  "azureblob://kopsstate/state/cluster.example.com/secrets",
				},
				EtcdClusters: []kops.EtcdClusterSpec{{
					Backups: &kops.EtcdBackupSpec{
						BackupStore: "azureblob://kopsstate/state/cluster.example.com/backups/etcd/main",
					},
				}},
			},
		},
		{
			name: "non-azure cluster is unaffected",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base:     "s3://my-bucket/cluster.example.com",
					Keypairs: "s3://my-bucket/cluster.example.com/pki",
				},
				EtcdClusters: []kops.EtcdClusterSpec{{
					Backups: &kops.EtcdBackupSpec{
						BackupStore: "s3://my-bucket/cluster.example.com/backups/etcd/main",
					},
				}},
			},
		},
		{
			name: "keypairs uses different storage account",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base:     "azureblob://kopsstate/state/cluster.example.com",
					Keypairs: "azureblob://otheracct/state/cluster.example.com/pki",
				},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.configStore.keypairs",
				},
			},
		},
		{
			name: "secrets uses different storage account",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base:    "azureblob://kopsstate/state/cluster.example.com",
					Secrets: "azureblob://otheracct/state/cluster.example.com/secrets",
				},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.configStore.secrets",
				},
			},
		},
		{
			name: "etcd backupStore uses different storage account",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base: "azureblob://kopsstate/state/cluster.example.com",
				},
				EtcdClusters: []kops.EtcdClusterSpec{{
					Backups: &kops.EtcdBackupSpec{
						BackupStore: "azureblob://otheracct/backups/etcd/main",
					},
				}},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.etcdClusters[0].backups.backupStore",
				},
			},
		},
		{
			name: "azureblob backupStore with non-azure configStore.base is rejected",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base: "s3://my-bucket/cluster.example.com",
				},
				EtcdClusters: []kops.EtcdClusterSpec{{
					Backups: &kops.EtcdBackupSpec{
						BackupStore: "azureblob://kopsstate/backups/etcd/main",
					},
				}},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.etcdClusters[0].backups.backupStore",
				},
			},
		},
		{
			name: "malformed azureblob configStore.base is rejected",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base: "azureblob://kopsstate",
				},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.configStore.base",
				},
			},
		},
		{
			name: "malformed azureblob keypairs is rejected",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base:     "azureblob://kopsstate/state/cluster.example.com",
					Keypairs: "azureblob://kopsstate",
				},
			},
			expected: []*field.Error{
				{
					Type:  field.ErrorTypeInvalid,
					Field: "spec.configStore.keypairs",
				},
			},
		},
		{
			name: "non-azure backup store with azure config base is allowed",
			spec: kops.ClusterSpec{
				ConfigStore: kops.ConfigStoreSpec{
					Base: "azureblob://kopsstate/state/cluster.example.com",
				},
				EtcdClusters: []kops.EtcdClusterSpec{{
					Backups: &kops.EtcdBackupSpec{
						BackupStore: "memfs://tests/cluster.example.com/backups/etcd/main",
					},
				}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errList := validateAzureBlobAccountUniformity(&tt.spec, field.NewPath("spec"))
			testFieldErrors(t, errList, tt.expected)
		})
	}
}

func TestValidateFileRepository(t *testing.T) {
	grid := []struct {
		Input          string
		CloudProvider  kops.CloudProviderID
		ExpectedErrors []string
	}{
		{
			Input: "https://example.com/files",
		},
		{
			Input: "http://example.com/files",
		},
		{
			Input:         "s3://example-k8s-assets/kops",
			CloudProvider: kops.CloudProviderAWS,
		},
		{
			Input:          "s3://example-k8s-assets/kops",
			CloudProvider:  kops.CloudProviderGCE,
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "s3://example-k8s-assets/kops",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:         "azureblob://exampleaccount/assets/kops",
			CloudProvider: kops.CloudProviderAzure,
		},
		{
			Input:          "azureblob://exampleaccount/assets/kops",
			CloudProvider:  kops.CloudProviderGCE,
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "azureblob://exampleaccount/assets/kops",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			// A container is required so that remapped assets share one container.
			Input:          "azureblob://exampleaccount",
			CloudProvider:  kops.CloudProviderAzure,
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			// Nodes download from GCS with the credentials of their service account.
			Input:         "gs://example-k8s-assets/kops",
			CloudProvider: kops.CloudProviderGCE,
		},
		{
			Input:          "gs://example-k8s-assets/kops",
			CloudProvider:  kops.CloudProviderAWS,
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "gs://example-k8s-assets/kops",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "example.com/files",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
		{
			Input:          "https://",
			ExpectedErrors: []string{"Invalid value::spec.assets.fileRepository"},
		},
	}
	for _, g := range grid {
		errs := validateFileRepository(g.Input, field.NewPath("spec", "assets", "fileRepository"), g.CloudProvider)
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateKubeletClusterDNS(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		invalid bool
	}{
		{name: "unset"},
		{name: "IPv4", input: "10.0.0.10"},
		{name: "IPv6", input: "2001:0db8::10"},
		{name: "multiple addresses", input: "10.0.0.10,2001:db8::10"},
		{name: "whitespace", input: " \t10.0.0.10 , 2001:db8::10\n"},
		{name: "invalid address", input: "10.0.0.10,not-an-ip", invalid: true},
		{name: "whitespace only", input: " \t\n", invalid: true},
		{name: "empty entry", input: "10.0.0.10,,2001:db8::10", invalid: true},
		{name: "leading comma", input: ",10.0.0.10", invalid: true},
		{name: "trailing comma", input: "10.0.0.10,", invalid: true},
		{name: "quoted address", input: `"10.0.0.10"`, invalid: true},
		{name: "quoted list", input: "'10.0.0.10,2001:db8::10'", invalid: true},
		{name: "newline within entry", input: "10.0.0.10\nnot-an-ip", invalid: true},
		{name: "CIDR", input: "10.0.0.10/24", invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateClusterDNS(tt.input, field.NewPath("spec", "kubelet", "clusterDNS"))
			var expected []string
			if tt.invalid {
				expected = []string{"Invalid value::spec.kubelet.clusterDNS"}
			}
			testErrors(t, tt.input, errs, expected)
		})
	}
}

func TestValidateKubeletTaints(t *testing.T) {
	grid := []struct {
		Input          kops.KubeletConfigSpec
		ExpectedErrors []string
	}{
		{
			Input:          kops.KubeletConfigSpec{},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{Taints: []string{"dedicated:NoSchedule", "dedicated=gpu:NoExecute"}},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{Taints: []string{"dedicated=gpu"}},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.taints[0]"},
		},
		{
			Input:          kops.KubeletConfigSpec{Taints: []string{"dedicated=gpu:NoSchedule", "dedicated"}},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.taints[1]"},
		},
		{
			Input:          kops.KubeletConfigSpec{Taints: []string{"dedicated=gpu:Unknown"}},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.taints[0]"},
		},
	}

	for _, g := range grid {
		errs := validateKubelet(&g.Input, &kops.Cluster{}, field.NewPath("spec", "kubelet"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateKubeletCgroupDriver(t *testing.T) {
	grid := []struct {
		Input          kops.KubeletConfigSpec
		ExpectedErrors []string
	}{
		{
			Input:          kops.KubeletConfigSpec{},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{CgroupDriver: "systemd"},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{CgroupDriver: "cgroupfs"},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{CgroupDriver: "cgroup-fs"},
			ExpectedErrors: []string{"Unsupported value::spec.kubelet.cgroupDriver"},
		},
	}

	for _, g := range grid {
		errs := validateKubelet(&g.Input, &kops.Cluster{}, field.NewPath("spec", "kubelet"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateKubeletKubeAPIBurst(t *testing.T) {
	grid := []struct {
		Input          kops.KubeletConfigSpec
		ExpectedErrors []string
	}{
		{
			Input:          kops.KubeletConfigSpec{},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{KubeAPIBurst: new(int32(0))},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{KubeAPIBurst: new(int32(1000))},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.KubeletConfigSpec{KubeAPIBurst: new(int32(-1))},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.kubeAPIBurst"},
		},
	}

	for _, g := range grid {
		errs := validateKubelet(&g.Input, &kops.Cluster{}, field.NewPath("spec", "kubelet"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateKubeletPackages(t *testing.T) {
	grid := []struct {
		Input          kops.KubeletConfigSpec
		ExpectedErrors []string
	}{
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64:  new("https://example.com/amd64/kubelet"),
					HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlArm64:  new("https://example.com/arm64/kubelet"),
					HashArm64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64: new("https://example.com/amd64/kubelet"),
				},
			},
			ExpectedErrors: []string{"Required value::spec.kubelet.packages.hashAmd64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					HashArm64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{"Required value::spec.kubelet.packages.urlArm64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64:  new("https://example.com/kubelet-amd64"),
					HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.urlAmd64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64:  new("https://example.com/amd64/kubelet?sig=abc"),
					HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.urlAmd64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlArm64:  new("https://example.com/kubelet-arm64"),
					HashArm64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.urlArm64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64:  new("example.com/amd64/kubelet"),
					HashAmd64: new("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"),
				},
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.urlAmd64"},
		},
		{
			Input: kops.KubeletConfigSpec{
				Packages: &kops.PackagesConfig{
					UrlAmd64:  new("https://example.com/amd64/kubelet"),
					HashAmd64: new("not-a-valid-sha256"),
				},
			},
			ExpectedErrors: []string{"Invalid value::spec.kubelet.packages.hashAmd64"},
		},
	}

	for _, g := range grid {
		errs := validateKubelet(&g.Input, &kops.Cluster{}, field.NewPath("spec", "kubelet"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}

func TestValidateNodeTerminationHandlerSQSMsgVisibilityTimeoutSeconds(t *testing.T) {
	grid := []struct {
		Input          kops.NodeTerminationHandlerSpec
		ExpectedErrors []string
	}{
		{
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true)},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true), SQSMsgVisibilityTimeoutSeconds: new(int32(1))},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true), SQSMsgVisibilityTimeoutSeconds: new(int32(119))},
			ExpectedErrors: []string{},
		},
		{
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true), SQSMsgVisibilityTimeoutSeconds: new(int32(0))},
			ExpectedErrors: []string{"Invalid value::spec.cloudProvider.aws.nodeTerminationHandler.sqsMsgVisibilityTimeoutSeconds"},
		},
		{
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true), SQSMsgVisibilityTimeoutSeconds: new(int32(120))},
			ExpectedErrors: []string{"Invalid value::spec.cloudProvider.aws.nodeTerminationHandler.sqsMsgVisibilityTimeoutSeconds"},
		},
		{
			// Not used outside of Queue Processor mode.
			Input:          kops.NodeTerminationHandlerSpec{Enabled: new(true), EnableSQSTerminationDraining: new(false), SQSMsgVisibilityTimeoutSeconds: new(int32(120))},
			ExpectedErrors: []string{},
		},
	}

	for _, g := range grid {
		errs := validateNodeTerminationHandler(&kops.Cluster{}, &g.Input, field.NewPath("spec", "cloudProvider", "aws", "nodeTerminationHandler"))
		testErrors(t, g.Input, errs, g.ExpectedErrors)
	}
}
