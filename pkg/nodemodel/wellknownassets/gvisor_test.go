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

package wellknownassets

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/kops/pkg/apis/kops"
	kopsmodel "k8s.io/kops/pkg/apis/kops/model"
	"k8s.io/kops/pkg/assets"
	"k8s.io/kops/util/pkg/architectures"
	"k8s.io/kops/util/pkg/vfs"
)

func gVisorTestModel(t *testing.T, version *string) kopsmodel.InstanceGroup {
	t.Helper()

	cluster := &kops.Cluster{}
	cluster.Spec.KubernetesVersion = "v1.36.0"
	ig := &kops.InstanceGroup{
		Spec: kops.InstanceGroupSpec{
			Role: kops.InstanceGroupRoleNode,
			Containerd: &kops.ContainerdConfig{
				GVisor: &kops.GVisorConfig{
					Enabled: new(true),
					Version: version,
				},
			},
		},
	}
	igModel, err := kopsmodel.ForInstanceGroup(cluster, ig)
	if err != nil {
		t.Fatalf("building instance group model: %v", err)
	}
	return igModel
}

func Test_FindGVisorAsset(t *testing.T) {
	tests := []struct {
		arch     architectures.Architecture
		wantURL  string
		wantHash string
	}{
		{
			arch:     architectures.ArchitectureAmd64,
			wantURL:  "https://storage.googleapis.com/gvisor/releases/release/20261109.0/x86_64/gvisor.tar.zstd",
			wantHash: "sha512:0a0041fd862f4ea3042a9db8d41c742f48a01f909699adc2a0256e46d85e53f97b82b9fd154b3dce636f62b8d557677639f91c77d13f3f875ff9fa535275393c",
		},
		{
			arch:     architectures.ArchitectureArm64,
			wantURL:  "https://storage.googleapis.com/gvisor/releases/release/20261109.0/aarch64/gvisor.tar.zstd",
			wantHash: "sha512:a0b5d911512ef5fe70e833821e653a90c4d06c7027246ee49423f1d2fe2b2a509389a637797248958b90e49a069bb079ecde860efe1871b1d980ec0fe17e18ac",
		},
	}

	assetBuilder := assets.NewAssetBuilder(vfs.Context, nil, false)

	for _, version := range []*string{nil, new(gVisorDefaultVersion)} {
		igModel := gVisorTestModel(t, version)
		for _, test := range tests {
			t.Run(string(test.arch), func(t *testing.T) {
				asset, err := FindGVisorAsset(igModel, assetBuilder, test.arch)
				if err != nil {
					t.Fatalf("FindGVisorAsset: %v", err)
				}
				if asset.DownloadURL.String() != test.wantURL {
					t.Errorf("got URL %q, want %q", asset.DownloadURL, test.wantURL)
				}
				if asset.SHAValue.String() != test.wantHash {
					t.Errorf("got hash %q, want %q", asset.SHAValue, test.wantHash)
				}
			})
		}
	}
}

func Test_FindGVisorAsset_Version(t *testing.T) {
	const version = "20261116.0"
	paths := map[architectures.Architecture]string{
		architectures.ArchitectureAmd64: "/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd",
		architectures.ArchitectureArm64: "/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd",
	}
	hashes := map[string]string{
		paths[architectures.ArchitectureAmd64]: strings.Repeat("a", 128),
		paths[architectures.ArchitectureArm64]: strings.Repeat("b", 128),
	}

	// A file repository with the checksums that gVisor publishes.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, found := hashes[strings.TrimSuffix(r.URL.Path, ".sha512")]
		if !found || !strings.HasSuffix(r.URL.Path, ".sha512") {
			// The VFS retries 404 and 5xx responses.
			http.Error(w, "not found", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, "%s  gvisor.tar.zstd\n", hash)
	}))
	t.Cleanup(server.Close)

	igModel := gVisorTestModel(t, new(version))
	assetBuilder := assets.NewAssetBuilder(vfs.NewVFSContext(), &kops.AssetsSpec{FileRepository: &server.URL}, false)

	for arch, path := range paths {
		t.Run(string(arch), func(t *testing.T) {
			asset, err := FindGVisorAsset(igModel, assetBuilder, arch)
			if err != nil {
				t.Fatalf("FindGVisorAsset: %v", err)
			}
			if got, want := asset.CanonicalURL.String(), "https://storage.googleapis.com"+path; got != want {
				t.Errorf("got URL %q, want %q", got, want)
			}
			if got, want := asset.DownloadURL.String(), server.URL+path; got != want {
				t.Errorf("got mirror URL %q, want %q", got, want)
			}
			if got, want := asset.SHAValue.String(), "sha512:"+hashes[path]; got != want {
				t.Errorf("got hash %q, want %q", got, want)
			}
		})
	}
}
