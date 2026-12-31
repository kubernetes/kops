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
	"context"
	"io"
	"os"
	"path"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kopsapi "k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/assets"
	"k8s.io/kops/pkg/client/simple/vfsclientset"
	"k8s.io/kops/pkg/featureflag"
	"k8s.io/kops/pkg/kopscodecs"
	"k8s.io/kops/pkg/model"
	"k8s.io/kops/pkg/model/iam"
	"k8s.io/kops/pkg/templates"
	"k8s.io/kops/pkg/testutils"
	"k8s.io/kops/pkg/testutils/golden"
	"k8s.io/kops/upup/models"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/bootstrapchannelbuilder"
	"k8s.io/kops/util/pkg/vfs"
)

func TestBootstrapChannelBuilder_BuildTasks(t *testing.T) {
	h := testutils.NewIntegrationTestHarness(t)
	defer h.Close()

	h.SetupMockAWS()

	runChannelBuilderTest(t, "simple", []string{"kops-controller.addons.k8s.io-k8s-1.16"})
	// Clusters with dns=none get an empty dns-controller manifest, so leftover resources are pruned
	runChannelBuilderTest(t, "dns-none", []string{"dns-controller.addons.k8s.io-k8s-1.12"})
	// Use cilium networking, proxy
	runChannelBuilderTest(t, "cilium", []string{"kops-controller.addons.k8s.io-k8s-1.16"})
	runChannelBuilderTest(t, "amazonvpc", []string{"networking.amazon-vpc-routed-eni-k8s-1.16"})
	runChannelBuilderTest(t, "amazonvpc-containerd", []string{"networking.amazon-vpc-routed-eni-k8s-1.16"})
	runChannelBuilderTest(t, "kindnet", []string{"networking.kindnet-k8s-1.32"})
	runChannelBuilderTest(t, "awsiamauthenticator/crd", []string{"authentication.aws-k8s-1.12"})
	runChannelBuilderTest(t, "awsiamauthenticator/mappings", []string{"authentication.aws-k8s-1.12"})
	runChannelBuilderTest(t, "metrics-server/insecure-1.19", []string{"metrics-server.addons.k8s.io-k8s-1.11"})
	runChannelBuilderTest(t, "metrics-server/secure-1.19", []string{"metrics-server.addons.k8s.io-k8s-1.11"})
	runChannelBuilderTest(t, "coredns", []string{"coredns.addons.k8s.io-k8s-1.12"})
}

func TestBootstrapChannelBuilder_ServiceAccountIAM(t *testing.T) {
	h := testutils.NewIntegrationTestHarness(t)
	defer h.Close()

	h.SetupMockAWS()

	featureflag.ParseFlags("+UseServiceAccountExternalPermissions")
	unsetFeatureFlag := func() {
		featureflag.ParseFlags("-UseServiceAccountExternalPermissions")
	}
	defer unsetFeatureFlag()
	runChannelBuilderTest(t, "service-account-iam", []string{"dns-controller.addons.k8s.io-k8s-1.12", "kops-controller.addons.k8s.io-k8s-1.16"})
}

func TestBootstrapChannelBuilder_AWSCloudController(t *testing.T) {
	h := testutils.NewIntegrationTestHarness(t)
	defer h.Close()

	h.SetupMockAWS()

	runChannelBuilderTest(t, "awscloudcontroller", []string{"aws-cloud-controller.addons.k8s.io-k8s-1.18"})
}

// TestBootstrapChannelBuilder_InstanceGroupAddonsWhenUpdatingOthers checks that the addons needed by
// some instance groups are kept in the channel when only other instance groups are being updated.
func TestBootstrapChannelBuilder_InstanceGroupAddonsWhenUpdatingOthers(t *testing.T) {
	h := testutils.NewIntegrationTestHarness(t)
	defer h.Close()

	h.SetupMockAWS()

	ctx := context.TODO()
	cluster, cloud, addonTemplates := loadChannelBuilderTestCluster(t, ctx, "simple")

	controlPlane := &kopsapi.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "control-plane"},
		Spec:       kopsapi.InstanceGroupSpec{Role: kopsapi.InstanceGroupRoleControlPlane},
	}
	gpuNodes := &kopsapi.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "gpu-nodes"},
		Spec: kopsapi.InstanceGroupSpec{
			Role:       kopsapi.InstanceGroupRoleNode,
			Containerd: &kopsapi.ContainerdConfig{NvidiaGPU: &kopsapi.NvidiaGPUConfig{Enabled: new(true)}},
		},
	}
	gvisorNodes := &kopsapi.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "gvisor-nodes"},
		Spec: kopsapi.InstanceGroupSpec{
			Role:       kopsapi.InstanceGroupRoleNode,
			Containerd: &kopsapi.ContainerdConfig{GVisor: &kopsapi.GVisorConfig{Enabled: new(true)}},
		},
	}
	kataNodes := &kopsapi.InstanceGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "kata-nodes"},
		Spec: kopsapi.InstanceGroupSpec{
			Role:       kopsapi.InstanceGroupRoleNode,
			Containerd: &kopsapi.ContainerdConfig{Kata: &kopsapi.KataConfig{Enabled: new(true)}},
		},
	}
	kopsModel := &model.KopsModelContext{
		IAMModelContext: iam.IAMModelContext{
			Cluster:      cluster,
			AWSAccountID: "123456789012",
			AWSPartition: "aws-test",
		},
		Region:            "us-east-1",
		AllInstanceGroups: []*kopsapi.InstanceGroup{controlPlane, gpuNodes, gvisorNodes, kataNodes},
		InstanceGroups:    []*kopsapi.InstanceGroup{controlPlane},
	}

	bcb := bootstrapchannelbuilder.NewBootstrapChannelBuilder(
		kopsModel,
		fi.LifecycleSync,
		assets.NewAssetBuilder(vfs.Context, cluster.Spec.Assets, false),
		addonTemplates,
		nil,
		&addonTemplateRenderer{modelContext: kopsModel, cloud: cloud},
	)
	c := &fi.CloudupModelBuilderContext{
		Tasks: make(map[string]fi.CloudupTask),
	}
	if err := bcb.Build(c); err != nil {
		t.Fatalf("error from BootstrapChannelBuilder Build: %v", err)
	}

	for _, addon := range []string{"nvidia.addons.k8s.io-k8s-1.16", "gvisor.addons.k8s.io-k8s-1.20", "kata.addons.k8s.io-k8s-1.20"} {
		if c.Tasks["AddonManifest/"+cluster.ObjectMeta.Name+"-addons-"+addon] == nil {
			t.Errorf("addon %q is not in the channel", addon)
		}
	}
}

// loadChannelBuilderTestCluster loads the cluster of a bootstrap channel builder test from
// tests/bootstrapchannelbuilder/<key>/cluster.yaml, populates its spec and loads the addon templates.
func loadChannelBuilderTestCluster(t *testing.T, ctx context.Context, key string) (*kopsapi.Cluster, fi.Cloud, *templates.Templates) {
	t.Helper()

	clusterYamlPath := path.Join("tests/bootstrapchannelbuilder/", key, "cluster.yaml")
	clusterYaml, err := os.ReadFile(clusterYamlPath)
	if err != nil {
		t.Fatalf("error reading cluster yaml file %q: %v", clusterYamlPath, err)
	}
	obj, _, err := kopscodecs.Decode(clusterYaml, nil)
	if err != nil {
		t.Fatalf("error parsing cluster yaml %q: %v", clusterYamlPath, err)
	}
	cluster := obj.(*kopsapi.Cluster)

	cloud, err := BuildCloud(cluster)
	if err != nil {
		t.Fatalf("error from BuildCloud: %v", err)
	}

	if err := PerformAssignments(cluster, vfs.Context, cloud); err != nil {
		t.Fatalf("error from PerformAssignments for %q: %v", key, err)
	}

	cluster, err = mockedPopulateClusterSpec(ctx, cluster, cloud)
	if err != nil {
		t.Fatalf("error from PopulateClusterSpec for %q: %v", key, err)
	}

	addonTemplates, err := templates.LoadTemplates(ctx, models.NewAssetPath("cloudup/resources"))
	if err != nil {
		t.Fatalf("error building templates for %q: %v", key, err)
	}
	return cluster, cloud, addonTemplates
}

func runChannelBuilderTest(t *testing.T, key string, addonManifests []string) {
	ctx := context.TODO()

	basedir := path.Join("tests/bootstrapchannelbuilder/", key)
	cluster, cloud, addonTemplates := loadChannelBuilderTestCluster(t, ctx, key)

	vfs.Context.ResetMemfsContext(true)

	basePath, err := vfs.Context.BuildVfsPath("memfs://tests")
	if err != nil {
		t.Errorf("error building vfspath: %v", err)
	}
	clientset := vfsclientset.NewVFSClientset(vfs.Context, basePath)

	secretStore, err := clientset.SecretStore(cluster)
	if err != nil {
		t.Error(err)
	}
	role := "arn:aws:iam::1234567890108:instance-profile/kops-custom-node-role"
	kopsModel := model.KopsModelContext{
		IAMModelContext: iam.IAMModelContext{
			Cluster:      cluster,
			AWSAccountID: "123456789012",
			AWSPartition: "aws-test",
		},
		Region: "us-east-1",
		InstanceGroups: []*kopsapi.InstanceGroup{
			{
				Spec: kopsapi.InstanceGroupSpec{
					IAM: &kopsapi.IAMProfileSpec{
						Profile: &role,
					},
					Role: kopsapi.InstanceGroupRoleNode,
				},
			},
			{
				Spec: kopsapi.InstanceGroupSpec{
					Role: kopsapi.InstanceGroupRoleNode,
				},
			},
		},
	}

	kopsModel.AllInstanceGroups = kopsModel.InstanceGroups

	addonRenderer := &addonTemplateRenderer{
		modelContext: &kopsModel,
		cloud:        cloud,
		secretStore:  secretStore,
	}

	bcb := bootstrapchannelbuilder.NewBootstrapChannelBuilder(
		&kopsModel,
		fi.LifecycleSync,
		assets.NewAssetBuilder(vfs.Context, cluster.Spec.Assets, false),
		addonTemplates,
		nil,
		addonRenderer,
	)

	context := &fi.CloudupModelBuilderContext{
		Tasks: make(map[string]fi.CloudupTask),
	}
	err = bcb.Build(context)
	if err != nil {
		t.Fatalf("error from BootstrapChannelBuilder Build: %v", err)
	}
	if context.Tasks["ManagedFile/"+cluster.ObjectMeta.Name+"-addons-bootstrap"] != nil {
		t.Fatalf("bootstrap addon manifest should be created as an BootstrapChannel task")
	}
	if context.Tasks["BootstrapChannel/"+cluster.ObjectMeta.Name+"-addons-bootstrap"] == nil {
		t.Fatalf("bootstrap addons channel task not found")
	}

	target := fi.NewCloudupDryRunTarget(assets.NewAssetBuilder(vfs.Context, cluster.Spec.Assets, false), false, io.Discard)
	cloudupContext, err := fi.NewCloudupContext(ctx, fi.DeletionProcessingModeDeleteIncludingDeferred, target, cluster, cloud, nil, secretStore, basePath, context.Tasks)
	if err != nil {
		t.Fatalf("error building cloudup context: %v", err)
	}

	{
		name := cluster.ObjectMeta.Name + "-addons-bootstrap"
		manifestTask := context.Tasks["BootstrapChannel/"+name]
		if manifestTask == nil {
			t.Fatalf("manifest task not found (%q)", name)
		}

		bootstrapChannelTask, ok := manifestTask.(*bootstrapchannelbuilder.BootstrapChannel)
		if !ok {
			t.Fatalf("expected BootstrapChannel task, got %T", manifestTask)
		}
		for _, dependency := range bootstrapChannelTask.GetDependencies(context.Tasks) {
			addonManifestTask, ok := dependency.(*bootstrapchannelbuilder.AddonManifest)
			if !ok {
				t.Fatalf("expected AddonManifest dependency, got %T", dependency)
			}
			if err := addonManifestTask.Normalize(cloudupContext); err != nil {
				t.Fatalf("error normalizing addon manifest %q: %v", fi.ValueOf(addonManifestTask.Name), err)
			}
		}
		if err := bootstrapChannelTask.Normalize(cloudupContext); err != nil {
			t.Fatalf("error normalizing addons channel: %v", err)
		}

		actualManifest, err := fi.ResourceAsString(bootstrapChannelTask.Contents)
		if err != nil {
			t.Fatalf("error getting manifest as string: %v", err)
		}

		expectedManifestPath := path.Join(basedir, "manifest.yaml")
		golden.AssertMatchesFile(t, actualManifest, expectedManifestPath)
	}

	for _, k := range addonManifests {
		name := cluster.ObjectMeta.Name + "-addons-" + k
		manifestTask := context.Tasks["AddonManifest/"+name]
		if manifestTask == nil {
			for k := range context.Tasks {
				t.Logf("found task %s", k)
			}
			t.Fatalf("manifest task not found (%q)", name)
		}

		addonManifestTask, ok := manifestTask.(*bootstrapchannelbuilder.AddonManifest)
		if !ok {
			t.Fatalf("expected AddonManifest task, got %T", manifestTask)
		}

		actualManifest, err := fi.ResourceAsString(addonManifestTask.Contents)
		if err != nil {
			t.Fatalf("error getting manifest as string: %v", err)
		}

		expectedManifestPath := path.Join(basedir, k+".yaml")
		golden.AssertMatchesFile(t, actualManifest, expectedManifestPath)
	}
}
