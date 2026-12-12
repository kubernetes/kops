/*
Copyright 2020 The Kubernetes Authors.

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

package server

import (
	"context"
	"crypto"
	"crypto/tls"
	"fmt"
	"os"
	"path"
	"sync"
	"time"

	"k8s.io/klog/v2"
	"k8s.io/kops/cmd/kops-controller/pkg/metrics"
	"k8s.io/kops/pkg/pki"
	"k8s.io/kops/upup/pkg/fi"
	"k8s.io/kops/util/pkg/vfs"
	"sigs.k8s.io/yaml"
)

type keystoreSnapshot struct {
	keys       map[string]keystoreEntry
	keySets    map[string]*fi.Keyset
	keypairIDs map[string]string
}

type keystore struct {
	basePath string
	cas      []string

	mu       sync.RWMutex
	snapshot *keystoreSnapshot
}

type keystoreEntry struct {
	certificate *pki.Certificate
	key         *pki.PrivateKey
	signer      crypto.Signer
}

var _ pki.Keystore = &keystore{}
var _ fi.CAStore = &keystore{}

// FindPrimaryKeypair implements pki.Keystore
func (k *keystore) FindPrimaryKeypair(ctx context.Context, name string) (*pki.Certificate, *pki.PrivateKey, error) {
	k.mu.RLock()
	snap := k.snapshot
	k.mu.RUnlock()

	entry, ok := snap.keys[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown CA %q", name)
	}
	return entry.certificate, entry.key, nil
}

// FindSigner returns the crypto.Signer for the given CA name, enabling future KMS/HSM backends.
func (k *keystore) FindSigner(name string) (*pki.Certificate, crypto.Signer, error) {
	k.mu.RLock()
	snap := k.snapshot
	k.mu.RUnlock()

	entry, ok := snap.keys[name]
	if !ok {
		return nil, nil, fmt.Errorf("unknown CA %q", name)
	}
	return entry.certificate, entry.signer, nil
}

// KeypairID returns the active keypair ID for the named CA.
func (k *keystore) KeypairID(name string) string {
	k.mu.RLock()
	snap := k.snapshot
	k.mu.RUnlock()
	return snap.keypairIDs[name]
}

// FindKeyset finds a Keyset. If the keyset is not found, it returns (nil, nil).
func (k *keystore) FindKeyset(ctx context.Context, name string) (*fi.Keyset, error) {
	k.mu.RLock()
	snap := k.snapshot
	k.mu.RUnlock()

	keySet, ok := snap.keySets[name]
	if !ok {
		return nil, nil
	}
	return keySet, nil
}

// CheckHealth verifies that all configured signing CAs are loaded and unexpired.
func (k *keystore) CheckHealth() error {
	k.mu.RLock()
	snap := k.snapshot
	k.mu.RUnlock()

	if snap == nil || len(snap.keys) == 0 {
		return fmt.Errorf("no signing CAs loaded")
	}
	now := time.Now()
	for _, name := range k.cas {
		entry, ok := snap.keys[name]
		if !ok || entry.certificate == nil || entry.certificate.Certificate == nil {
			return fmt.Errorf("signing CA %q is missing", name)
		}
		if now.After(entry.certificate.Certificate.NotAfter) {
			return fmt.Errorf("signing CA %q expired at %s", name, entry.certificate.Certificate.NotAfter.Format(time.RFC3339))
		}
	}
	return nil
}

// Reload atomically reloads CA certificates, keys, and keypair IDs from disk.
// On any error, the previous known-good snapshot remains active (fail static).
func (k *keystore) Reload() error {
	snap, err := loadKeystoreSnapshot(k.basePath, k.cas)
	if err != nil {
		return err
	}

	k.mu.Lock()
	k.snapshot = snap
	k.mu.Unlock()

	updateCAExpiryMetrics(snap)
	return nil
}

// StoreKeyset writes a Keyset to the store.
func (k *keystore) StoreKeyset(ctx context.Context, name string, keyset *fi.Keyset) error {
	return fmt.Errorf("server-side client does not support StoreKeyset")
}

// MirrorTo will copy secrets to a vfs.Path, which is often easier for a machine to read
func (k *keystore) MirrorTo(ctx context.Context, basedir vfs.Path) error {
	return fmt.Errorf("server-side client does not support MirrorTo")
}

// ListKeysets will return all the KeySets.
func (k *keystore) ListKeysets() (map[string]*fi.Keyset, error) {
	return nil, fmt.Errorf("server-side client does not support ListKeysets")
}

func newKeystore(basePath string, cas []string) (*keystore, map[string]string, error) {
	snap, err := loadKeystoreSnapshot(basePath, cas)
	if err != nil {
		return nil, nil, err
	}

	ks := &keystore{
		basePath: basePath,
		cas:      append([]string(nil), cas...),
		snapshot: snap,
	}
	updateCAExpiryMetrics(snap)
	return ks, snap.keypairIDs, nil
}

func loadKeystoreSnapshot(basePath string, cas []string) (*keystoreSnapshot, error) {
	snap := &keystoreSnapshot{
		keys:    map[string]keystoreEntry{},
		keySets: map[string]*fi.Keyset{},
	}
	for _, name := range cas {
		certBytes, err := os.ReadFile(path.Join(basePath, name+".crt"))
		if err != nil {
			return nil, fmt.Errorf("reading %q certificate: %w", name, err)
		}
		certificate, err := pki.ParsePEMCertificate(certBytes)
		if err != nil {
			return nil, fmt.Errorf("parsing %q certificate: %w", name, err)
		}

		keyBytes, err := os.ReadFile(path.Join(basePath, name+".key"))
		if err != nil {
			return nil, fmt.Errorf("reading %q key: %w", name, err)
		}
		key, err := pki.ParsePEMPrivateKey(keyBytes)
		if err != nil {
			return nil, fmt.Errorf("parsing %q key: %w", name, err)
		}

		snap.keys[name] = keystoreEntry{
			certificate: certificate,
			key:         key,
			signer:      key.Key,
		}
	}

	var keypairIDs map[string]string
	keypairIDsBytes, err := os.ReadFile(path.Join(basePath, "keypair-ids.yaml"))
	if err != nil {
		return nil, fmt.Errorf("reading keypair-ids.yaml: %w", err)
	}
	if err := yaml.Unmarshal(keypairIDsBytes, &keypairIDs); err != nil {
		return nil, fmt.Errorf("parsing keypair-ids.yaml: %w", err)
	}
	snap.keypairIDs = keypairIDs

	for name, keypairID := range keypairIDs {
		entry, found := snap.keys[name]
		if !found {
			// keypair-ids.yaml also includes CAs this server is not configured to serve (e.g. the etcd CAs).
			klog.V(2).Infof("keypair %q found in keypair IDs, not loaded as a served CA", name)
			continue
		}
		primary := &fi.KeysetItem{
			Id:          keypairID,
			Certificate: entry.certificate,
			PrivateKey:  entry.key,
		}
		keyset := &fi.Keyset{
			Primary: primary,
			Items:   map[string]*fi.KeysetItem{primary.Id: primary},
		}
		snap.keySets[name] = keyset
	}

	return snap, nil
}

func updateCAExpiryMetrics(snap *keystoreSnapshot) {
	for name, entry := range snap.keys {
		if entry.certificate != nil && entry.certificate.Certificate != nil {
			metrics.CANotAfterTimestampSeconds.WithLabelValues(name).Set(float64(entry.certificate.Certificate.NotAfter.Unix()))
		}
	}
}

// reloadingTLSCert serves a TLS keypair from disk and reloads it atomically when files change.
// If a reload fails (e.g., partial write during rotation), the last valid certificate stays active.
type reloadingTLSCert struct {
	certPath string
	keyPath  string

	mu          sync.RWMutex
	cert        *tls.Certificate
	certModTime time.Time
	keyModTime  time.Time
}

func newReloadingTLSCert(certPath, keyPath string) (*reloadingTLSCert, error) {
	r := &reloadingTLSCert{
		certPath: certPath,
		keyPath:  keyPath,
	}
	if err := r.reload(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *reloadingTLSCert) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	cert := r.cert
	r.mu.RUnlock()
	if cert == nil {
		return nil, fmt.Errorf("no server TLS certificate loaded")
	}
	return cert, nil
}

func (r *reloadingTLSCert) reloadIfChanged() error {
	certStat, err := os.Stat(r.certPath)
	if err != nil {
		return err
	}
	keyStat, err := os.Stat(r.keyPath)
	if err != nil {
		return err
	}

	r.mu.RLock()
	unchanged := r.cert != nil && certStat.ModTime().Equal(r.certModTime) && keyStat.ModTime().Equal(r.keyModTime)
	r.mu.RUnlock()
	if unchanged {
		return nil
	}

	return r.reload()
}

func (r *reloadingTLSCert) reload() error {
	certStat, err := os.Stat(r.certPath)
	if err != nil {
		return fmt.Errorf("stat server cert %q: %w", r.certPath, err)
	}
	keyStat, err := os.Stat(r.keyPath)
	if err != nil {
		return fmt.Errorf("stat server key %q: %w", r.keyPath, err)
	}
	cert, err := tls.LoadX509KeyPair(r.certPath, r.keyPath)
	if err != nil {
		return fmt.Errorf("loading server TLS keypair: %w", err)
	}

	r.mu.Lock()
	r.cert = &cert
	r.certModTime = certStat.ModTime()
	r.keyModTime = keyStat.ModTime()
	r.mu.Unlock()
	return nil
}
