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
	"strings"

	"github.com/blang/semver/v4"

	"k8s.io/kops/pkg/apis/kops"
	"k8s.io/kops/pkg/apis/kops/model"
	"k8s.io/kops/pkg/assets"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/architectures"
)

const (
	kataStaticURLTemplate = "https://github.com/kata-containers/kata-containers/releases/download/%s/kata-static-%s-%s.tar.zst"
)

// FindKataAsset resolves the Kata Containers static release archive for the instance group and architecture.
func FindKataAsset(ig model.InstanceGroup, assetBuilder *assets.AssetBuilder, arch architectures.Architecture) (*assets.FileAsset, error) {
	if !ig.HasKata() {
		return nil, nil
	}
	kata := ig.KataSpec()
	if kata == nil {
		return nil, nil
	}

	canonicalURL := ""
	knownHash := ""

	if kata.Packages != nil {
		if arch == architectures.ArchitectureAmd64 && kata.Packages.UrlAmd64 != nil && kata.Packages.HashAmd64 != nil {
			canonicalURL = fi.ValueOf(kata.Packages.UrlAmd64)
			knownHash = fi.ValueOf(kata.Packages.HashAmd64)
		}
		if arch == architectures.ArchitectureArm64 && kata.Packages.UrlArm64 != nil && kata.Packages.HashArm64 != nil {
			canonicalURL = fi.ValueOf(kata.Packages.UrlArm64)
			knownHash = fi.ValueOf(kata.Packages.HashArm64)
		}
	}

	if canonicalURL == "" {
		version := strings.TrimPrefix(fi.ValueOf(kata.Version), "v")
		if version == "" {
			version = kops.KataDefaultVersion
		}
		u, err := findKataVersionURL(arch, version)
		if err != nil {
			return nil, err
		}
		canonicalURL = u
	}

	return buildFileAsset(assetBuilder, canonicalURL, knownHash)
}

func findKataVersionURL(arch architectures.Architecture, version string) (string, error) {
	if _, err := semver.Parse(version); err != nil {
		return "", fmt.Errorf("unable to parse kata version string %q: %w", version, err)
	}
	switch arch {
	case architectures.ArchitectureAmd64, architectures.ArchitectureArm64:
		return fmt.Sprintf(kataStaticURLTemplate, version, version, arch), nil
	default:
		return "", fmt.Errorf("unknown arch for kata asset: %q", arch)
	}
}
