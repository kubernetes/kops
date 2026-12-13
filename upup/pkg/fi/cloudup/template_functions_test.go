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

package cloudup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	stdtemplate "text/template"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gcemock "k8s.io/kops/cloudmock/gce"
	kopscontrollerconfig "k8s.io/kops/cmd/kops-controller/pkg/config"
	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/featureflag"
	"k8s.io/kops/third_party/forked/text/template"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/fitasks"
)

var _ func(*TemplateFunctions, stdtemplate.FuncMap, fi.SecretStore) error = (*TemplateFunctions).AddTo

func TestTemplateFunctionsKopsControllerConfigLinode(t *testing.T) {
	cluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "linode.example.com"},
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				Linode: &kops.LinodeSpec{},
			},
			KubeProxy: &kops.KubeProxyConfig{},
		},
	}
	tf := &TemplateFunctions{}
	tf.Cluster = cluster

	configJSON, err := tf.KopsControllerConfig()
	if err != nil {
		t.Fatalf("KopsControllerConfig() error = %v", err)
	}

	config := &kopscontrollerconfig.Options{}
	if err := json.Unmarshal([]byte(configJSON), config); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if config.Server == nil || config.Server.Provider.Linode == nil {
		t.Fatalf("Linode verifier configuration was not generated: %s", configJSON)
	}
	if config.Server.Provider.Linode.ClusterName != "linode.example.com" {
		t.Fatalf("expected Linode verifier ClusterName %q, got %q", "linode.example.com", config.Server.Provider.Linode.ClusterName)
	}
}

func TestTemplateFunctionsKopsControllerConfigClusterNameAllClouds(t *testing.T) {
	cases := []struct {
		name   string
		spec   kops.CloudProviderSpec
		verify func(*testing.T, *kopscontrollerconfig.Options, string)
	}{
		{
			name: "hetzner",
			spec: kops.CloudProviderSpec{Hetzner: &kops.HetznerSpec{}},
			verify: func(t *testing.T, o *kopscontrollerconfig.Options, want string) {
				if o.Server.Provider.Hetzner == nil || o.Server.Provider.Hetzner.ClusterName != want {
					t.Fatalf("hetzner ClusterName mismatch: %+v", o.Server.Provider.Hetzner)
				}
			},
		},
		{
			name: "openstack",
			spec: kops.CloudProviderSpec{Openstack: &kops.OpenstackSpec{}},
			verify: func(t *testing.T, o *kopscontrollerconfig.Options, want string) {
				if o.Server.Provider.OpenStack == nil || o.Server.Provider.OpenStack.ClusterName != want {
					t.Fatalf("openstack ClusterName mismatch: %+v", o.Server.Provider.OpenStack)
				}
			},
		},
		{
			name: "do",
			spec: kops.CloudProviderSpec{DO: &kops.DOSpec{}},
			verify: func(t *testing.T, o *kopscontrollerconfig.Options, want string) {
				if o.Server.Provider.DigitalOcean == nil || o.Server.Provider.DigitalOcean.ClusterName != want {
					t.Fatalf("do ClusterName mismatch: %+v", o.Server.Provider.DigitalOcean)
				}
			},
		},
		{
			name: "scaleway",
			spec: kops.CloudProviderSpec{Scaleway: &kops.ScalewaySpec{}},
			verify: func(t *testing.T, o *kopscontrollerconfig.Options, want string) {
				if o.Server.Provider.Scaleway == nil || o.Server.Provider.Scaleway.ClusterName != want {
					t.Fatalf("scaleway ClusterName mismatch: %+v", o.Server.Provider.Scaleway)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clusterName := tc.name + ".example.com"
			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName},
				Spec: kops.ClusterSpec{
					CloudProvider: tc.spec,
					KubeProxy:     &kops.KubeProxyConfig{},
				},
			}
			configJSON, err := tf.KopsControllerConfig()
			if err != nil {
				t.Fatalf("KopsControllerConfig: %v", err)
			}
			cfg := &kopscontrollerconfig.Options{}
			if err := json.Unmarshal([]byte(configJSON), cfg); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			tc.verify(t, cfg, clusterName)
		})
	}
}

func Test_TemplateFunctions_CloudControllerConfigArgv(t *testing.T) {
	tests := []struct {
		desc          string
		cluster       *kops.Cluster
		expectedArgv  []string
		expectedError error
	}{
		{
			desc: "Default Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{},
			}},
			expectedArgv: []string{
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "Log Level Configuration",
			cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					CloudProvider: kops.CloudProviderSpec{
						Openstack: &kops.OpenstackSpec{},
					},
					ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
						LogLevel: 3,
					},
				},
			},
			expectedArgv: []string{
				"--v=3",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "ExternalCloudControllerManager CloudProvider Configuration",
			cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
						CloudProvider: string(kops.CloudProviderOpenstack),
						LogLevel:      3,
					},
				},
			},
			expectedArgv: []string{
				"--cloud-provider=openstack",
				"--v=3",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "No CloudProvider Configuration",
			cluster: &kops.Cluster{
				Spec: kops.ClusterSpec{
					ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
						LogLevel: 3,
					},
				},
			},
			expectedError: fmt.Errorf("Cloud Provider is not set"),
		},
		{
			desc: "k8s cluster name",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					ClusterName: "k8s",
				},
			}},
			expectedArgv: []string{
				"--cluster-name=k8s",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "Default Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					Master: "127.0.0.1",
				},
			}},
			expectedArgv: []string{
				"--master=127.0.0.1",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "Cluster-cidr Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					ClusterCIDR: "10.0.0.0/24",
				},
			}},
			expectedArgv: []string{
				"--cluster-cidr=10.0.0.0/24",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "AllocateNodeCIDRs Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					AllocateNodeCIDRs: new(true),
				},
			}},
			expectedArgv: []string{
				"--allocate-node-cidrs=true",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "ConfigureCloudRoutes Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					ConfigureCloudRoutes: new(true),
				},
			}},
			expectedArgv: []string{
				"--configure-cloud-routes=true",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "CIDRAllocatorType Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					CIDRAllocatorType: new("RangeAllocator"),
				},
			}},
			expectedArgv: []string{
				"--cidr-allocator-type=RangeAllocator",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "CIDRAllocatorType Configuration",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					UseServiceAccountCredentials: new(false),
				},
			}},
			expectedArgv: []string{
				"--use-service-account-credentials=false",
				"--v=2",
				"--cloud-provider=openstack",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "Leader Election",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					LeaderElection: &kops.LeaderElectionConfiguration{LeaderElect: new(true)},
				},
			}},
			expectedArgv: []string{
				"--leader-elect=true",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
		{
			desc: "Disable Controller",
			cluster: &kops.Cluster{Spec: kops.ClusterSpec{
				CloudProvider: kops.CloudProviderSpec{
					Openstack: &kops.OpenstackSpec{},
				},
				ExternalCloudControllerManager: &kops.CloudControllerManagerConfig{
					Controllers: []string{"*", "-nodeipam"},
				},
			}},
			expectedArgv: []string{
				"--controllers=*,-nodeipam",
				"--v=2",
				"--cloud-provider=openstack",
				"--use-service-account-credentials=true",
				"--cloud-config=/etc/kubernetes/cloud.config",
			},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.desc, func(t *testing.T) {
			tf := &TemplateFunctions{}
			tf.Cluster = testCase.cluster

			actual, error := tf.CloudControllerConfigArgv()
			if !reflect.DeepEqual(error, testCase.expectedError) {
				t.Errorf("Error differs: %+v instead of %+v", error, testCase.expectedError)
			}
			if !reflect.DeepEqual(actual, testCase.expectedArgv) {
				t.Errorf("Argv differs: %+v instead of %+v", actual, testCase.expectedArgv)
			}
		})
	}
}

func TestKopsFeatureEnabled(t *testing.T) {
	tests := []struct {
		name          string
		featureFlags  string
		featureName   string
		expectedValue bool
		expectError   bool
	}{
		{
			name:         "Missing feature",
			featureFlags: "",
			featureName:  "NonExistingFeature",
			expectError:  true,
		},
		{
			name:          "Existing feature",
			featureFlags:  "+Scaleway",
			featureName:   "Scaleway",
			expectError:   false,
			expectedValue: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			featureflag.ParseFlags(tc.featureFlags)
			tf := &TemplateFunctions{}
			value, err := tf.kopsFeatureEnabled(tc.featureName)
			if err != nil && !tc.expectError {
				t.Errorf("unexpected error: %s", err)
			}
			if err == nil && tc.expectError {
				t.Errorf("expected error, got nil")
			}
			if value != tc.expectedValue {
				t.Errorf("expected value %t, got %t", tc.expectedValue, value)
			}
		})
	}
}

func TestUseSELinuxMount(t *testing.T) {
	// Restore the default (enabled) once done; the flag state is process-global.
	defer featureflag.ParseFlags("+SELinuxMount")

	tests := []struct {
		name           string
		featureFlags   string
		selinuxEnabled bool
		expected       bool
	}{
		{
			name:           "flag enabled, containerd selinux disabled",
			featureFlags:   "+SELinuxMount",
			selinuxEnabled: false,
			expected:       false,
		},
		{
			name:           "flag enabled, containerd selinux enabled",
			featureFlags:   "+SELinuxMount",
			selinuxEnabled: true,
			expected:       true,
		},
		{
			name:           "flag disabled, containerd selinux enabled",
			featureFlags:   "-SELinuxMount",
			selinuxEnabled: true,
			expected:       false,
		},
		{
			name:           "flag disabled, containerd selinux disabled",
			featureFlags:   "-SELinuxMount",
			selinuxEnabled: false,
			expected:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			featureflag.ParseFlags(tc.featureFlags)

			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{
				Spec: kops.ClusterSpec{
					KubernetesVersion: "1.32.0",
					Containerd: &kops.ContainerdConfig{
						SeLinuxEnabled: tc.selinuxEnabled,
					},
				},
			}

			if actual := tf.UseSELinuxMount(); actual != tc.expected {
				t.Errorf("UseSELinuxMount() = %t, want %t", actual, tc.expected)
			}
		})
	}
}

func TestHasHighlyAvailableControlPlane(t *testing.T) {
	tests := []struct {
		name              string
		allInstanceGroups []*kops.InstanceGroup
		instanceGroups    []*kops.InstanceGroup
		expectedHA        bool
	}{
		{
			name: "Single control plane node",
			allInstanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1a"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			instanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			expectedHA: false,
		},
		{
			name: "Multiple control plane nodes",
			allInstanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1a"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1b"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			instanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			expectedHA: true,
		},
		{
			name: "Multiple control plane nodes with filtered instance groups (regression test)",
			allInstanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1a"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1b"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1c"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			instanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "nodes"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode},
				},
			},
			expectedHA: true,
		},
		{
			name: "Three control plane nodes",
			allInstanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1a"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1b"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1c"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
			},
			instanceGroups: []*kops.InstanceGroup{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1a"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1b"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "master-us-east-1c"},
					Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleControlPlane},
				},
			},
			expectedHA: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tf := &TemplateFunctions{}
			tf.AllInstanceGroups = tc.allInstanceGroups
			tf.InstanceGroups = tc.instanceGroups

			actual := tf.HasHighlyAvailableControlPlane()
			if actual != tc.expectedHA {
				t.Errorf("expected HA to be %t, got %t", tc.expectedHA, actual)
			}
		})
	}
}

func TestTemplateFunctions_TaskHelpers(t *testing.T) {
	tf := &TemplateFunctions{}
	tf.Cluster = &kops.Cluster{}
	tf.tasks = map[string]fi.CloudupTask{
		"ManagedFile/zeta": &fitasks.ManagedFile{
			Name:     new("zeta"),
			Location: new("addons/zeta.yaml"),
		},
		"ManagedFile/alpha": &fitasks.ManagedFile{
			Name:     new("alpha"),
			Location: new("addons/alpha.yaml"),
		},
	}

	if !tf.HasTask("ManagedFile", "alpha") {
		t.Fatalf("expected alpha task to exist")
	}
	if tf.HasTask("ManagedFile", "missing") {
		t.Fatalf("did not expect missing task to exist")
	}

	task, err := tf.Task("ManagedFile", "alpha")
	if err != nil {
		t.Fatalf("Task returned error: %v", err)
	}
	if key, err := tf.TaskKey(task); err != nil || key != "ManagedFile/alpha" {
		t.Fatalf("unexpected task key %q, err=%v", key, err)
	}

	tasks, err := tf.TasksByType("ManagedFile")
	if err != nil {
		t.Fatalf("TasksByType returned error: %v", err)
	}
	var gotKeys []string
	for _, task := range tasks {
		key, err := tf.TaskKey(task)
		if err != nil {
			t.Fatalf("TaskKey returned error: %v", err)
		}
		gotKeys = append(gotKeys, key)
	}
	expectedKeys := []string{"ManagedFile/alpha", "ManagedFile/zeta"}
	if !reflect.DeepEqual(gotKeys, expectedKeys) {
		t.Fatalf("unexpected task order %v", gotKeys)
	}

	// AddTo remains source-compatible with callers using the standard library FuncMap.
	stdlibFuncMap := stdtemplate.FuncMap{}
	if err := tf.AddTo(stdlibFuncMap, nil); err != nil {
		t.Fatalf("AddTo returned error: %v", err)
	}

	tmpl, err := template.New("tasks").Funcs(stdlibFuncMap).Parse(`{{ TaskKey (Task "ManagedFile" "alpha") }}|{{ range $task := TasksByType "ManagedFile" }}{{ TaskKey $task }};{{ end }}`)
	if err != nil {
		t.Fatalf("error parsing template: %v", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, tf.Cluster.Spec); err != nil {
		t.Fatalf("error executing template: %v", err)
	}

	if actual := buf.String(); actual != "ManagedFile/alpha|ManagedFile/alpha;ManagedFile/zeta;" {
		t.Fatalf("unexpected rendered template %q", actual)
	}
}

func TestGetClusterAutoscalerNodeGroupsGCE(t *testing.T) {
	cloud := gcemock.InstallMockGCECloud("us-test1", "testproject")

	cluster := &kops.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "minimal.example.com"},
		Spec: kops.ClusterSpec{
			CloudProvider: kops.CloudProviderSpec{
				GCE: &kops.GCESpec{},
			},
		},
	}

	newIG := func(name string, minSize, maxSize int32, zones []string) *kops.InstanceGroup {
		return &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kops.InstanceGroupSpec{
				Role:    kops.InstanceGroupRoleNode,
				MinSize: new(minSize),
				MaxSize: new(maxSize),
				Zones:   zones,
			},
		}
	}

	migURL := func(zone, name string) string {
		return fmt.Sprintf("https://www.googleapis.com/compute/v1/projects/testproject/zones/%s/instanceGroups/%s", zone, name)
	}

	grid := []struct {
		desc     string
		ig       *kops.InstanceGroup
		expected map[string]ClusterAutoscalerNodeGroup
	}{
		{
			desc: "single zone",
			ig:   newIG("nodes", 1, 10, []string{"us-test1-a"}),
			expected: map[string]ClusterAutoscalerNodeGroup{
				"nodes": {MinSize: 1, MaxSize: 10, Other: migURL("us-test1-a", "a-nodes-minimal-example-com")},
			},
		},
		{
			desc: "multiple zones split min and max",
			ig:   newIG("nodes", 1, 3, []string{"us-test1-a", "us-test1-b", "us-test1-c"}),
			expected: map[string]ClusterAutoscalerNodeGroup{
				"nodes-us-test1-a": {MinSize: 1, MaxSize: 1, Other: migURL("us-test1-a", "a-nodes-minimal-example-com")},
				"nodes-us-test1-b": {MinSize: 0, MaxSize: 1, Other: migURL("us-test1-b", "b-nodes-minimal-example-com")},
				"nodes-us-test1-c": {MinSize: 0, MaxSize: 1, Other: migURL("us-test1-c", "c-nodes-minimal-example-com")},
			},
		},
		{
			desc: "max size smaller than zone count skips empty zones",
			ig:   newIG("nodes", 1, 1, []string{"us-test1-a", "us-test1-b", "us-test1-c"}),
			expected: map[string]ClusterAutoscalerNodeGroup{
				"nodes-us-test1-a": {MinSize: 1, MaxSize: 1, Other: migURL("us-test1-a", "a-nodes-minimal-example-com")},
			},
		},
	}

	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			tf := &TemplateFunctions{cloud: cloud}
			tf.Cluster = cluster
			tf.AllInstanceGroups = []*kops.InstanceGroup{g.ig}
			tf.InstanceGroups = tf.AllInstanceGroups

			actual, err := tf.GetClusterAutoscalerNodeGroups()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %+v, got %+v", g.expected, actual)
			}
		})
	}
}

func TestGetClusterAutoscalerNodeGroupsWhenUpdatingSomeInstanceGroups(t *testing.T) {
	newIG := func(name string) *kops.InstanceGroup {
		return &kops.InstanceGroup{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kops.InstanceGroupSpec{
				Role:        kops.InstanceGroupRoleNode,
				MachineType: "cx22",
				MinSize:     new(int32(1)),
				MaxSize:     new(int32(3)),
				Subnets:     []string{"fsn1"},
			},
		}
	}
	nodesA, nodesB := newIG("nodes-a"), newIG("nodes-b")

	grid := []struct {
		desc          string
		cloudProvider kops.CloudProviderSpec
		expected      map[string]ClusterAutoscalerNodeGroup
	}{
		{
			desc:          "AWS",
			cloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			expected: map[string]ClusterAutoscalerNodeGroup{
				"nodes-a": {MinSize: 1, MaxSize: 3, Other: "nodes-a.minimal.example.com"},
				"nodes-b": {MinSize: 1, MaxSize: 3, Other: "nodes-b.minimal.example.com"},
			},
		},
		{
			// The Hetzner autoscaler needs the node config of every node group, which can only be
			// rendered for the instance groups being updated.
			desc:          "Hetzner",
			cloudProvider: kops.CloudProviderSpec{Hetzner: &kops.HetznerSpec{}},
			expected: map[string]ClusterAutoscalerNodeGroup{
				"nodes-a": {MinSize: 1, MaxSize: 3, Other: "cx22:fsn1:nodes-a"},
			},
		},
	}
	for _, g := range grid {
		t.Run(g.desc, func(t *testing.T) {
			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "minimal.example.com"},
				Spec:       kops.ClusterSpec{CloudProvider: g.cloudProvider},
			}
			tf.AllInstanceGroups = []*kops.InstanceGroup{nodesA, nodesB}
			tf.InstanceGroups = []*kops.InstanceGroup{nodesA}

			actual, err := tf.GetClusterAutoscalerNodeGroups()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(actual, g.expected) {
				t.Errorf("expected %+v, got %+v", g.expected, actual)
			}
		})
	}
}

func TestGetClusterAutoscalerNodeGroupsAzure(t *testing.T) {
	for _, tc := range []struct {
		name          string
		igName        string
		azureName     string
		resourceGroup string
		excluded      bool
	}{
		{name: "managed resource group", igName: "nodes", azureName: "nodes"},
		{name: "dotted instance group", igName: "nodes.special", azureName: "nodes.special"},
		{name: "shared resource group", igName: "nodes", azureName: "nodes.cluster.example.com", resourceGroup: "shared"},
		{name: "excluded instance group", igName: "nodes", azureName: "nodes", excluded: true},
		{name: "excluded instance group in shared resource group", igName: "nodes", azureName: "nodes.cluster.example.com", resourceGroup: "shared", excluded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Naming must work without an Azure client or VMSS tasks, for every target.
			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster.example.com"},
				Spec:       kops.ClusterSpec{CloudProvider: kops.CloudProviderSpec{Azure: &kops.AzureSpec{ResourceGroupName: tc.resourceGroup}}},
			}
			tf.AllInstanceGroups = []*kops.InstanceGroup{{
				ObjectMeta: metav1.ObjectMeta{Name: tc.igName},
				Spec:       kops.InstanceGroupSpec{Role: kops.InstanceGroupRoleNode, MinSize: new(int32(1)), MaxSize: new(int32(1))},
			}}
			if !tc.excluded {
				tf.InstanceGroups = tf.AllInstanceGroups
			}
			groups, err := tf.GetClusterAutoscalerNodeGroups()
			if err != nil {
				t.Fatal(err)
			}
			want := ClusterAutoscalerNodeGroup{MinSize: 1, MaxSize: 1, Other: tc.azureName}
			if groups[tc.igName] != want {
				t.Errorf("got %+v, want %+v", groups[tc.igName], want)
			}
		})
	}
}

func TestTemplateFunctionsExternalDNS(t *testing.T) {
	sharedArgs := []string{
		"--events",
		"--source=ingress",
		"--source=pod",
		"--source=service",
		"--compatibility=kops-dns-controller",
		"--policy=sync",
		"--ignore-non-host-network-pods",
	}
	ownerArgs := []string{
		"--registry=txt",
		"--txt-owner-id=kops-cluster.example.com",
		"--zone-id-filter=Z1AFAKE1ZON3YO",
	}

	tests := []struct {
		desc          string
		cloudProvider kops.CloudProviderSpec
		expectedImage string
		expectedArgv  []string
	}{
		{
			desc:          "AWS",
			cloudProvider: kops.CloudProviderSpec{AWS: &kops.AWSSpec{}},
			expectedImage: "registry.k8s.io/external-dns/external-dns:v0.24.0",
			expectedArgv: slices.Concat(
				[]string{"--provider=aws"},
				sharedArgs,
				[]string{"--enable-legacy-annotation-prefix", "--expose-internal-ipv6"},
				ownerArgs,
			),
		},
		{
			desc:          "GCE",
			cloudProvider: kops.CloudProviderSpec{GCE: &kops.GCESpec{Project: "testproject"}},
			expectedImage: "registry.k8s.io/external-dns/external-dns:v0.24.0",
			expectedArgv: slices.Concat(
				[]string{"--provider=google", "--google-project=testproject"},
				sharedArgs,
				[]string{"--enable-legacy-annotation-prefix", "--expose-internal-ipv6"},
				ownerArgs,
			),
		},
		{
			desc:          "OpenStack",
			cloudProvider: kops.CloudProviderSpec{Openstack: &kops.OpenstackSpec{}},
			expectedImage: "registry.k8s.io/external-dns/external-dns:v0.16.1",
			expectedArgv: slices.Concat(
				[]string{"--provider=designate"},
				sharedArgs,
				ownerArgs,
			),
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			tf := &TemplateFunctions{}
			tf.Cluster = &kops.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster.example.com"},
				Spec: kops.ClusterSpec{
					CloudProvider: test.cloudProvider,
					DNSZone:       "Z1AFAKE1ZON3YO",
					ExternalDNS:   &kops.ExternalDNSConfig{Provider: kops.ExternalDNSProviderExternalDNS},
				},
			}

			if image := tf.ExternalDNSImage(); image != test.expectedImage {
				t.Errorf("ExternalDNSImage() = %q, expected %q", image, test.expectedImage)
			}

			argv, err := tf.ExternalDNSArgv()
			if err != nil {
				t.Fatalf("ExternalDNSArgv() error = %v", err)
			}
			if !reflect.DeepEqual(argv, test.expectedArgv) {
				t.Errorf("ExternalDNSArgv() = %q, expected %q", argv, test.expectedArgv)
			}
		})
	}
}
