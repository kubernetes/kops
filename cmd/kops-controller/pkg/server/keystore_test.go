/*
Copyright 2026 The Kubernetes Authors.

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
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/kops/upup/pkg/fi"
)

func TestKeystoreHotReloadAndFailStatic(t *testing.T) {
	dir := t.TempDir()
	writeTestCAFiles(t, dir, "kp-v1", time.Now().Add(24*time.Hour))

	ks, _, err := newKeystore(dir, []string{fi.CertificateIDCA})
	if err != nil {
		t.Fatalf("newKeystore: %v", err)
	}
	if err := ks.CheckHealth(); err != nil {
		t.Fatalf("expected healthy keystore, got: %v", err)
	}
	if got := ks.KeypairID(fi.CertificateIDCA); got != "kp-v1" {
		t.Fatalf("expected kp-v1, got %q", got)
	}
	if _, signer, err := ks.FindSigner(fi.CertificateIDCA); err != nil || signer == nil {
		t.Fatalf("expected valid crypto.Signer, got signer=%v err=%v", signer, err)
	}

	// Rotate CA and keypair-ids.yaml on disk and hot-reload.
	writeTestCAFiles(t, dir, "kp-v2", time.Now().Add(48*time.Hour))
	if err := ks.Reload(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if got := ks.KeypairID(fi.CertificateIDCA); got != "kp-v2" {
		t.Fatalf("expected kp-v2 after reload, got %q", got)
	}

	// Corrupt disk file: reload must error while keeping active kp-v2 intact (fail static).
	if err := os.WriteFile(filepath.Join(dir, fi.CertificateIDCA+".crt"), []byte("corrupt"), 0o600); err != nil {
		t.Fatalf("writing corrupt cert: %v", err)
	}
	if err := ks.Reload(); err == nil {
		t.Fatalf("expected error reloading corrupt CA cert")
	}
	if got := ks.KeypairID(fi.CertificateIDCA); got != "kp-v2" {
		t.Fatalf("fail-static violated: expected kp-v2, got %q", got)
	}
	if cert, key, err := ks.FindPrimaryKeypair(context.Background(), fi.CertificateIDCA); err != nil || cert == nil || key == nil {
		t.Fatalf("active keypair should still work after failed reload: err=%v", err)
	}

	// Expired CA fails CheckHealth.
	writeTestCAFiles(t, dir, "kp-expired", time.Now().Add(-time.Minute))
	if err := ks.Reload(); err != nil {
		t.Fatalf("reloading expired CA: %v", err)
	}
	if err := ks.CheckHealth(); err == nil {
		t.Fatalf("expected CheckHealth to fail for expired CA")
	}
}

func TestReloadingTLSCert(t *testing.T) {
	dir := t.TempDir()
	writeTestCAFiles(t, dir, "tls-v1", time.Now().Add(24*time.Hour))
	certPath := filepath.Join(dir, fi.CertificateIDCA+".crt")
	keyPath := filepath.Join(dir, fi.CertificateIDCA+".key")

	rc, err := newReloadingTLSCert(certPath, keyPath)
	if err != nil {
		t.Fatalf("newReloadingTLSCert: %v", err)
	}
	c1, err := rc.GetCertificate(nil)
	if err != nil || c1 == nil {
		t.Fatalf("GetCertificate initial: err=%v", err)
	}

	// Write a new keypair with bumped mtime.
	writeTestCAFiles(t, dir, "tls-v2", time.Now().Add(48*time.Hour))
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(certPath, future, future)
	_ = os.Chtimes(keyPath, future, future)

	if err := rc.reloadIfChanged(); err != nil {
		t.Fatalf("reloadIfChanged: %v", err)
	}
	c2, err := rc.GetCertificate(nil)
	if err != nil || c2 == nil {
		t.Fatalf("GetCertificate after reload: err=%v", err)
	}
	if string(c1.Certificate[0]) == string(c2.Certificate[0]) {
		t.Fatalf("expected certificate bytes to change after hot-reload")
	}

	// Corrupt key on disk -> reload fails, previous cert stays active.
	_ = os.WriteFile(keyPath, []byte("not-a-key"), 0o600)
	future2 := future.Add(2 * time.Second)
	_ = os.Chtimes(keyPath, future2, future2)
	if err := rc.reloadIfChanged(); err == nil {
		t.Fatalf("expected error on corrupt key reload")
	}
	c3, err := rc.GetCertificate(nil)
	if err != nil || string(c3.Certificate[0]) != string(c2.Certificate[0]) {
		t.Fatalf("expected fail-static active cert to remain unchanged")
	}
}
