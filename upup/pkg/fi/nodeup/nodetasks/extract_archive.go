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

package nodetasks

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"k8s.io/klog/v2"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/upup/pkg/fi/nodeup/local"
)

const archiveHashMarkerFile = ".kops-archive-hash"

// ExtractArchive atomically extracts a zstd-compressed tar archive into Dest,
// preserving file modes, symlinks, and hardlinks.
// If StripPrefix is non-empty, only entries under StripPrefix are extracted and
// the prefix is removed, preventing stray entries from touching paths outside Dest.
type ExtractArchive struct {
	Name        string      `json:"name"`
	Dest        string      `json:"dest"`
	StripPrefix string      `json:"stripPrefix,omitempty"`
	Hash        string      `json:"hash,omitempty"`
	Source      fi.Resource `json:"-"`

	Deps []fi.NodeupTask `json:"-"`
}

var (
	_ fi.NodeupTask            = (*ExtractArchive)(nil)
	_ fi.HasName               = (*ExtractArchive)(nil)
	_ fi.NodeupHasDependencies = (*ExtractArchive)(nil)
)

func (e *ExtractArchive) String() string {
	return fmt.Sprintf("ExtractArchive: %s -> %s", e.Name, e.Dest)
}

func (e *ExtractArchive) GetName() *string {
	if e.Name != "" {
		return new(e.Name)
	}
	return new(e.Dest)
}

func (e *ExtractArchive) GetDependencies(tasks map[string]fi.NodeupTask) []fi.NodeupTask {
	return e.Deps
}

func (e *ExtractArchive) Find(c *fi.NodeupContext) (*ExtractArchive, error) {
	if e.Dest == "" || e.Hash == "" {
		return nil, nil
	}
	info, err := os.Stat(e.Dest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	marker, err := os.ReadFile(filepath.Join(e.Dest, archiveHashMarkerFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(marker)) != e.Hash {
		return nil, nil
	}
	return &ExtractArchive{
		Name:        e.Name,
		Dest:        e.Dest,
		StripPrefix: e.StripPrefix,
		Hash:        e.Hash,
		Source:      e.Source,
	}, nil
}

func (e *ExtractArchive) Run(c *fi.NodeupContext) error {
	return fi.NodeupDefaultDeltaRunMethod(e, c)
}

func (e *ExtractArchive) CheckChanges(a, expected, changes *ExtractArchive) error {
	return nil
}

func (_ *ExtractArchive) RenderLocal(_ *local.LocalTarget, a, e, changes *ExtractArchive) error {
	return e.extract()
}

func (e *ExtractArchive) extract() error {
	if e.Dest == "" {
		return fmt.Errorf("ExtractArchive Dest must be set")
	}
	if e.Source == nil {
		return fmt.Errorf("ExtractArchive Source must be set for %q", e.Dest)
	}

	dest := filepath.Clean(e.Dest)
	parent := filepath.Dir(dest)
	base := filepath.Base(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("creating parent directory %q: %w", parent, err)
	}

	staging, err := os.MkdirTemp(parent, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating staging directory under %q: %w", parent, err)
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			if rmErr := os.RemoveAll(staging); rmErr != nil {
				klog.Warningf("failed to clean up staging directory %q: %v", staging, rmErr)
			}
		}
	}()
	if err := os.Chmod(staging, 0o755); err != nil {
		return fmt.Errorf("chmod staging directory %q: %w", staging, err)
	}

	klog.Infof("Extracting archive %s into %s", e.Name, dest)
	reader, err := e.Source.Open()
	if err != nil {
		return fmt.Errorf("opening archive source %q: %w", e.Name, err)
	}
	if closer, ok := reader.(io.Closer); ok {
		defer closer.Close()
	}

	if err := extractTarZstd(reader, staging, dest, e.StripPrefix); err != nil {
		return fmt.Errorf("extracting archive %q to %q: %w", e.Name, dest, err)
	}

	if e.Hash != "" {
		if err := os.WriteFile(filepath.Join(staging, archiveHashMarkerFile), []byte(e.Hash+"\n"), 0o644); err != nil {
			return fmt.Errorf("writing archive hash marker: %w", err)
		}
	}

	backup := filepath.Join(parent, "."+base+".old")
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("removing stale backup %q: %w", backup, err)
	}
	hadExisting := false
	if _, err := os.Lstat(dest); err == nil {
		if err := os.Rename(dest, backup); err != nil {
			return fmt.Errorf("moving existing %q to backup: %w", dest, err)
		}
		hadExisting = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %q: %w", dest, err)
	}

	if err := os.Rename(staging, dest); err != nil {
		if hadExisting {
			if restoreErr := os.Rename(backup, dest); restoreErr != nil {
				klog.Errorf("failed to restore backup %q -> %q: %v", backup, dest, restoreErr)
			}
		}
		return fmt.Errorf("renaming staging directory into %q: %w", dest, err)
	}
	keepStaging = true

	if hadExisting {
		if err := os.RemoveAll(backup); err != nil {
			klog.Warningf("failed to remove backup directory %q: %v", backup, err)
		}
	}
	return nil
}

func extractTarZstd(r io.Reader, staging, finalDest, stripPrefix string) error {
	zr, err := zstd.NewReader(r)
	if err != nil {
		return fmt.Errorf("initializing zstd reader: %w", err)
	}
	defer zr.Close()

	prefix := strings.Trim(path.Clean("/"+stripPrefix), "/")
	type dirMode struct {
		path string
		mode os.FileMode
	}
	var dirModes []dirMode
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			for i := len(dirModes) - 1; i >= 0; i-- {
				if err := os.Chmod(dirModes[i].path, dirModes[i].mode); err != nil {
					return err
				}
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading tar header: %w", err)
		}

		rel, include, err := normalizeArchiveMember(hdr.Name, prefix)
		if err != nil {
			return err
		}
		if !include || rel == "" {
			continue
		}

		target := filepath.Join(staging, filepath.FromSlash(rel))
		if !isWithinDir(staging, target) {
			return fmt.Errorf("archive entry %q escapes destination", hdr.Name)
		}
		mode := os.FileMode(hdr.Mode) & 0o777

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
			dirModes = append(dirModes, dirMode{path: target, mode: mode})
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode|0o200)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, tr)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := validateSymlinkTarget(rel, hdr.Linkname, staging, finalDest); err != nil {
				return fmt.Errorf("archive symlink %q -> %q: %w", hdr.Name, hdr.Linkname, err)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			linkRel, linkInclude, err := normalizeArchiveMember(hdr.Linkname, prefix)
			if err != nil {
				return err
			}
			if !linkInclude || linkRel == "" {
				return fmt.Errorf("archive hardlink %q -> %q points outside prefix %q", hdr.Name, hdr.Linkname, prefix)
			}
			linkTarget := filepath.Join(staging, filepath.FromSlash(linkRel))
			if !isWithinDir(staging, linkTarget) {
				return fmt.Errorf("archive hardlink %q -> %q escapes destination", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := os.Link(linkTarget, target); err != nil {
				return err
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			// Handled by archive/tar.
		default:
			return fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
	}
}

func normalizeArchiveMember(name, prefix string) (string, bool, error) {
	if strings.ContainsRune(name, '\x00') {
		return "", false, fmt.Errorf("archive entry %q contains NUL byte", name)
	}
	cleaned := path.Clean(strings.TrimPrefix(name, "/"))
	if cleaned == "." || cleaned == "" {
		return "", false, nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, fmt.Errorf("archive entry %q traverses outside root", name)
	}
	if prefix == "" {
		return cleaned, true, nil
	}
	if cleaned == prefix {
		return "", true, nil
	}
	if rest, ok := strings.CutPrefix(cleaned, prefix+"/"); ok {
		return rest, true, nil
	}
	return "", false, nil
}

func validateSymlinkTarget(rel, linkname, staging, finalDest string) error {
	if filepath.IsAbs(linkname) {
		if !isWithinDir(finalDest, filepath.Clean(linkname)) {
			return fmt.Errorf("escapes destination %q", finalDest)
		}
		return nil
	}
	resolved := filepath.Clean(filepath.Join(staging, filepath.Dir(filepath.FromSlash(rel)), filepath.FromSlash(linkname)))
	if !isWithinDir(staging, resolved) {
		return fmt.Errorf("escapes destination")
	}
	return nil
}

func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
