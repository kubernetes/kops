/*
Copyright The Kubernetes Authors.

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

package gcetasks

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcemock "k8s.io/kops/cloudmock/gce"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/cloudup/gce"
	"k8s.io/kops/upup/pkg/fi/cloudup/terraform"
)

func TestGuessMachineTypeInfo(t *testing.T) {
	tests := []struct {
		machineType       string
		supportsMigration bool
	}{
		{machineType: "", supportsMigration: true},
		{machineType: "n4-standard-4", supportsMigration: true},
		{machineType: "c4a-standard-4", supportsMigration: true},
		{machineType: "e2-medium", supportsMigration: true},
		// GPU machine families cannot be live migrated.
		{machineType: "a3-highgpu-8g", supportsMigration: false},
		{machineType: "a4x-highgpu-4g", supportsMigration: false},
		{machineType: "g2-standard-4", supportsMigration: false},
		// Bare metal machine types cannot be live migrated.
		{machineType: "c4a-highmem-96-metal", supportsMigration: false},
		{machineType: "c4a-standard-96-metal", supportsMigration: false},
		{machineType: "c3-standard-192-metal", supportsMigration: false},
		{machineType: "c4-highmem-288-lssd-metal", supportsMigration: false},
		{machineType: "z3-highmem-192-highlssd-metal", supportsMigration: false},
	}

	for _, tc := range tests {
		t.Run(cmp.Or(tc.machineType, "empty"), func(t *testing.T) {
			info, err := guessMachineTypeInfo(tc.machineType)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if info.SupportsMigration != tc.supportsMigration {
				t.Errorf("SupportsMigration = %v, want %v", info.SupportsMigration, tc.supportsMigration)
			}

			wantOnHostMaintenance := "MIGRATE"
			if !tc.supportsMigration {
				wantOnHostMaintenance = "TERMINATE"
			}
			scheduling := buildScheduling(info, new(false), nil, nil)
			if scheduling.OnHostMaintenance != wantOnHostMaintenance {
				t.Errorf("OnHostMaintenance = %q, want %q", scheduling.OnHostMaintenance, wantOnHostMaintenance)
			}
		})
	}
}

func TestInstanceTemplateSubnetRegion(t *testing.T) {
	newTemplate := func(subnetRegion *string) *InstanceTemplate {
		return &InstanceTemplate{
			Name:            new("nodes-east"),
			NamePrefix:      new("nodes-east"),
			Lifecycle:       fi.LifecycleSync,
			Network:         &Network{Name: new("default")},
			Subnet:          &Subnet{Name: new("sn-east"), Region: subnetRegion},
			MachineType:     new("n4-standard-4"),
			BootDiskImage:   new("ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20240423"),
			BootDiskSizeGB:  new(int64(64)),
			BootDiskType:    new("hyperdisk-balanced"),
			CanIPForward:    new(true),
			HasExternalIP:   new(false),
			Tags:            []string{"k8s-node"},
			Scopes:          []string{"compute-rw"},
			ServiceAccounts: []*ServiceAccount{{Email: new("default"), Shared: new(true)}},
		}
	}

	t.Run("mapToGCE", func(t *testing.T) {
		gotEast, err := newTemplate(new("us-east1")).mapToGCE("test-project", "us-central1")
		if err != nil {
			t.Fatalf("mapToGCE error: %v", err)
		}
		wantEast := "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-east1/subnetworks/sn-east"
		if got := gotEast.Properties.NetworkInterfaces[0].Subnetwork; got != wantEast {
			t.Errorf("Subnetwork = %q, want %q", got, wantEast)
		}

		gotFallback, err := newTemplate(nil).mapToGCE("test-project", "us-central1")
		if err != nil {
			t.Fatalf("mapToGCE error: %v", err)
		}
		wantFallback := "https://www.googleapis.com/compute/v1/projects/test-project/regions/us-central1/subnetworks/sn-east"
		if got := gotFallback.Properties.NetworkInterfaces[0].Subnetwork; got != wantFallback {
			t.Errorf("Subnetwork = %q, want %q", got, wantFallback)
		}
	})

	t.Run("render_gce_and_find", func(t *testing.T) {
		cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-sr")
		target := gce.NewGCEAPITarget(cloud)
		tmpl := newTemplate(new("us-east1"))
		if err := tmpl.RenderGCE(target, nil, tmpl, tmpl); err != nil {
			t.Fatalf("RenderGCE error: %v", err)
		}

		ctx := &fi.CloudupContext{T: fi.CloudupSubContext{Cloud: cloud}}
		found, err := newTemplate(new("us-east1")).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if found == nil || found.Subnet == nil || fi.ValueOf(found.Subnet.Region) != "us-east1" {
			t.Fatalf("expected Find to return Subnet.Region=us-east1, got %+v", found)
		}

		notFound, err := newTemplate(new("us-central1")).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if notFound != nil {
			t.Errorf("expected Find for primary region not to match secondary-region template")
		}
	})

	t.Run("render_terraform", func(t *testing.T) {
		renderHCL := func(subnetRegion *string) string {
			t.Helper()
			cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-tf")
			outDir := t.TempDir()
			target := terraform.NewTerraformTarget(cloud, "test-project-tf", outDir, nil)
			tmpl := newTemplate(subnetRegion)
			if err := tmpl.RenderTerraform(target, nil, tmpl, tmpl); err != nil {
				t.Fatalf("RenderTerraform error: %v", err)
			}
			if err := target.Finish(nil); err != nil {
				t.Fatalf("Finish error: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(outDir, "kubernetes.tf"))
			if err != nil {
				t.Fatalf("ReadFile error: %v", err)
			}
			return string(b)
		}

		extractTemplateBlock := func(hcl string) string {
			t.Helper()
			idx := strings.Index(hcl, `resource "google_compute_instance_template"`)
			if idx == -1 {
				t.Fatalf("missing google_compute_instance_template block in:\n%s", hcl)
			}
			return hcl[idx:]
		}

		hclEast := extractTemplateBlock(renderHCL(new("us-east1")))
		if !strings.Contains(hclEast, `"us-east1"`) || !strings.Contains(hclEast, "region") {
			t.Errorf("expected secondary-region template HCL to set region = us-east1, got:\n%s", hclEast)
		}

		hclPrimary := extractTemplateBlock(renderHCL(new("us-central1")))
		if strings.Contains(hclPrimary, "region") {
			t.Errorf("expected primary-region template HCL to omit region, got:\n%s", hclPrimary)
		}

		hclNil := extractTemplateBlock(renderHCL(nil))
		if strings.Contains(hclNil, "region") {
			t.Errorf("expected nil-region template HCL to omit region, got:\n%s", hclNil)
		}
	})
}

func TestInstanceTemplateNestedVirtualization(t *testing.T) {
	newTemplate := func(nestedVirt *bool) *InstanceTemplate {
		return &InstanceTemplate{
			Name:                       new("nodes"),
			NamePrefix:                 new("nodes"),
			Lifecycle:                  fi.LifecycleSync,
			Network:                    &Network{Name: new("default")},
			MachineType:                new("n2-standard-4"),
			BootDiskImage:              new("ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20240423"),
			BootDiskSizeGB:             new(int64(64)),
			BootDiskType:               new("pd-standard"),
			CanIPForward:               new(true),
			HasExternalIP:              new(true),
			EnableNestedVirtualization: nestedVirt,
			Tags:                       []string{"k8s-node"},
			Scopes:                     []string{"compute-rw"},
			ServiceAccounts:            []*ServiceAccount{{Email: new("default"), Shared: new(true)}},
		}
	}

	t.Run("enabled", func(t *testing.T) {
		tmpl := newTemplate(new(true))
		gceTmpl, err := tmpl.mapToGCE("test-project", "us-central1")
		if err != nil {
			t.Fatalf("mapToGCE error: %v", err)
		}
		if gceTmpl.Properties.AdvancedMachineFeatures == nil || !gceTmpl.Properties.AdvancedMachineFeatures.EnableNestedVirtualization {
			t.Fatalf("expected EnableNestedVirtualization=true, got %+v", gceTmpl.Properties.AdvancedMachineFeatures)
		}

		for _, nv := range []*bool{nil, new(false)} {
			disabledTmpl, err := newTemplate(nv).mapToGCE("test-project", "us-central1")
			if err != nil {
				t.Fatalf("mapToGCE error: %v", err)
			}
			if disabledTmpl.Properties.AdvancedMachineFeatures != nil {
				t.Fatalf("expected nil AdvancedMachineFeatures for nestedVirt=%v, got %+v", nv, disabledTmpl.Properties.AdvancedMachineFeatures)
			}
			if matches(gceTmpl, disabledTmpl) {
				t.Errorf("expected enabled and disabled templates not to match")
			}
		}
	})

	t.Run("render_gce_and_find", func(t *testing.T) {
		cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-nv")
		target := gce.NewGCEAPITarget(cloud)
		tmpl := newTemplate(new(true))
		if err := tmpl.RenderGCE(target, nil, tmpl, tmpl); err != nil {
			t.Fatalf("RenderGCE error: %v", err)
		}

		ctx := &fi.CloudupContext{T: fi.CloudupSubContext{Cloud: cloud}}
		found, err := newTemplate(new(true)).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if found == nil || !fi.ValueOf(found.EnableNestedVirtualization) {
			t.Fatalf("expected Find to return template with EnableNestedVirtualization=true, got %+v", found)
		}

		notFound, err := newTemplate(nil).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if notFound != nil {
			t.Errorf("expected Find with disabled nested virtualization not to match enabled template")
		}
	})

	t.Run("terraform_rendering", func(t *testing.T) {
		cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-tf")
		renderHCL := func(nv *bool) string {
			t.Helper()
			outDir := t.TempDir()
			target := terraform.NewTerraformTarget(cloud, "test-project-tf", outDir, nil)
			tmpl := newTemplate(nv)
			if err := tmpl.RenderTerraform(target, nil, tmpl, tmpl); err != nil {
				t.Fatalf("RenderTerraform error: %v", err)
			}
			if err := target.Finish(map[string]fi.CloudupTask{}); err != nil {
				t.Fatalf("Finish error: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(outDir, "kubernetes.tf"))
			if err != nil {
				t.Fatalf("ReadFile error: %v", err)
			}
			return string(data)
		}

		enabledHCL := renderHCL(new(true))
		if !strings.Contains(enabledHCL, "advanced_machine_features") || !strings.Contains(enabledHCL, "enable_nested_virtualization = true") {
			t.Errorf("expected advanced_machine_features with enable_nested_virtualization = true, got:\n%s", enabledHCL)
		}

		for _, nv := range []*bool{nil, new(false)} {
			disabledHCL := renderHCL(nv)
			if strings.Contains(disabledHCL, "advanced_machine_features") {
				t.Errorf("expected no advanced_machine_features when nestedVirt=%v, got:\n%s", nv, disabledHCL)
			}
		}
	})
}

func TestInstanceTemplateNetworkOptions(t *testing.T) {
	newTemplate := func(nicType, tier *string) *InstanceTemplate {
		return &InstanceTemplate{
			Name:                     new("nodes"),
			NamePrefix:               new("nodes"),
			Lifecycle:                fi.LifecycleSync,
			Network:                  &Network{Name: new("default")},
			MachineType:              new("c4-standard-48"),
			BootDiskImage:            new("ubuntu-os-cloud/ubuntu-2404-noble-amd64-v20240423"),
			BootDiskSizeGB:           new(int64(64)),
			BootDiskType:             new("hyperdisk-balanced"),
			CanIPForward:             new(true),
			HasExternalIP:            new(false),
			NicType:                  nicType,
			TotalEgressBandwidthTier: tier,
			Tags:                     []string{"k8s-node"},
			Scopes:                   []string{"compute-rw"},
			ServiceAccounts:          []*ServiceAccount{{Email: new("default"), Shared: new(true)}},
		}
	}

	t.Run("render_gce_and_find", func(t *testing.T) {
		cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-net")
		target := gce.NewGCEAPITarget(cloud)
		tmpl := newTemplate(new("IDPF"), new("TIER_1"))
		if err := tmpl.RenderGCE(target, nil, tmpl, tmpl); err != nil {
			t.Fatalf("RenderGCE error: %v", err)
		}

		ctx := &fi.CloudupContext{T: fi.CloudupSubContext{Cloud: cloud}}
		found, err := newTemplate(new("IDPF"), new("TIER_1")).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if found == nil || fi.ValueOf(found.NicType) != "IDPF" || fi.ValueOf(found.TotalEgressBandwidthTier) != "TIER_1" {
			t.Fatalf("unexpected Find result: %+v", found)
		}

		notFound, err := newTemplate(new("GVNIC"), new("TIER_1")).Find(ctx)
		if err != nil {
			t.Fatalf("Find error: %v", err)
		}
		if notFound != nil {
			t.Errorf("expected Find with different NicType not to match")
		}
	})

	t.Run("terraform_rendering", func(t *testing.T) {
		cloud := gcemock.InstallMockGCECloud("us-central1", "test-project-net-tf")
		renderHCL := func(nicType, tier *string) string {
			t.Helper()
			outDir := t.TempDir()
			target := terraform.NewTerraformTarget(cloud, "test-project-net-tf", outDir, nil)
			tmpl := newTemplate(nicType, tier)
			if err := tmpl.RenderTerraform(target, nil, tmpl, tmpl); err != nil {
				t.Fatalf("RenderTerraform error: %v", err)
			}
			if err := target.Finish(map[string]fi.CloudupTask{}); err != nil {
				t.Fatalf("Finish error: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(outDir, "kubernetes.tf"))
			if err != nil {
				t.Fatalf("ReadFile error: %v", err)
			}
			return string(data)
		}

		setHCL := renderHCL(new("GVNIC"), new("TIER_1"))
		for _, want := range []string{
			`nic_type = "GVNIC"`,
			"network_performance_config {",
			`total_egress_bandwidth_tier = "TIER_1"`,
		} {
			if !strings.Contains(setHCL, want) {
				t.Errorf("expected HCL to contain %q, got:\n%s", want, setHCL)
			}
		}

		unsetHCL := renderHCL(nil, nil)
		for _, unwanted := range []string{"nic_type", "network_performance_config"} {
			if strings.Contains(unsetHCL, unwanted) {
				t.Errorf("expected unset HCL to omit %q, got:\n%s", unwanted, unsetHCL)
			}
		}
	})
}
