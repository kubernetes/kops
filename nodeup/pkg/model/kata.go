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

package model

import (
	"fmt"
	"path"
	"regexp"

	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/nodetasks"
	"k8s.io/kops/util/pkg/architectures"
)

const (
	kataInstallDir      = "/opt/kata"
	kataArchivePrefix   = "opt/kata"
	kataModulesLoadPath = "/etc/modules-load.d/kata.conf"
	kataModulesLoadBody = "kvm\nvhost\nvhost_net\nvhost_vsock\n"
)

var kataArchivePattern = regexp.MustCompile(`(?:^|/)kata-static-[^/]+\.tar\.zst$`)

// KataBuilder installs the Kata Containers static release into /opt/kata.
type KataBuilder struct {
	*NodeupModelContext
}

var _ fi.NodeupModelBuilder = &KataBuilder{}

// Build adds tasks to extract the Kata Containers archive and persist required kernel modules.
func (b *KataBuilder) Build(c *fi.NodeupModelBuilderContext) error {
	if !b.InstallKataRuntime() {
		return nil
	}

	name, resource, err := b.findKataArchive()
	if err != nil {
		return err
	}

	hash := ""
	if hasSource, ok := resource.(fi.HasSource); ok && hasSource.GetSource() != nil && hasSource.GetSource().Hash != nil {
		hash = hasSource.GetSource().Hash.String()
	}

	c.AddTask(&nodetasks.ExtractArchive{
		Name:        name,
		Dest:        kataInstallDir,
		StripPrefix: kataArchivePrefix,
		Hash:        hash,
		Source:      resource,
	})

	c.AddTask(&nodetasks.File{
		Path:     kataModulesLoadPath,
		Contents: fi.NewStringResource(kataModulesLoadBody),
		Type:     nodetasks.FileType_File,
		Mode:     new("0644"),
	})

	return nil
}

func (b *KataBuilder) findKataArchive() (string, fi.Resource, error) {
	if b.Assets == nil {
		return "", nil, fmt.Errorf("asset store is nil; cannot locate Kata Containers archive")
	}

	if kata := b.NodeupConfig.Kata; kata != nil && kata.Packages != nil {
		var overrideURL string
		switch b.Architecture {
		case architectures.ArchitectureAmd64:
			overrideURL = fi.ValueOf(kata.Packages.UrlAmd64)
		case architectures.ArchitectureArm64:
			overrideURL = fi.ValueOf(kata.Packages.UrlArm64)
		}
		if overrideURL != "" {
			key := path.Base(overrideURL)
			res, err := b.Assets.Find(key, "")
			if err != nil {
				return "", nil, fmt.Errorf("finding Kata Containers archive %q: %w", key, err)
			}
			if res == nil {
				return "", nil, fmt.Errorf("Kata Containers archive %q not found in assets", key)
			}
			return key, res, nil
		}
	}

	name, res, err := b.Assets.FindMatch(kataArchivePattern)
	if err != nil {
		return "", nil, fmt.Errorf("finding Kata Containers archive: %w", err)
	}
	return name, res, nil
}
