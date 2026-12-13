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
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"time"

	"k8s.io/kops/pkg/pki"
)

const (
	minRSAKeyBits = 2048
	maxRSAKeyBits = 4096
)

// parsePublicKeyOrCSR parses and validates a client-supplied PEM public key or PKCS#10 CSR.
// When a CERTIFICATE REQUEST is supplied, its self-signature is verified (Proof of Possession).
func parsePublicKeyOrCSR(pemData string) (crypto.PublicKey, error) {
	block, rest := pem.Decode([]byte(pemData))
	if block == nil {
		return nil, fmt.Errorf("decoding pem public key")
	}
	if len(rest) > 0 {
		// Ignore trailing whitespace only; reject trailing PEM blocks.
		if extra, _ := pem.Decode(rest); extra != nil {
			return nil, fmt.Errorf("unexpected trailing PEM block")
		}
	}

	var pub crypto.PublicKey
	switch block.Type {
	case "RSA PUBLIC KEY":
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing key: %w", err)
		}
		rsaKey, ok := key.(*rsa.PublicKey)
		if !ok {
			return nil, fmt.Errorf("PEM block RSA PUBLIC KEY contained %T", key)
		}
		pub = rsaKey
	case "PUBLIC KEY":
		key, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing key: %w", err)
		}
		pub = key
	case "CERTIFICATE REQUEST":
		csr, err := x509.ParseCertificateRequest(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing certificate request: %w", err)
		}
		if err := csr.CheckSignature(); err != nil {
			return nil, fmt.Errorf("verifying CSR proof of possession: %w", err)
		}
		pub = csr.PublicKey
	default:
		return nil, fmt.Errorf("unexpected key type %q", block.Type)
	}

	if err := validatePublicKey(pub); err != nil {
		return nil, err
	}
	return pub, nil
}

func validatePublicKey(pub crypto.PublicKey) error {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		bits := k.N.BitLen()
		if bits < minRSAKeyBits {
			return fmt.Errorf("RSA key size %d bits is below minimum %d", bits, minRSAKeyBits)
		}
		if bits > maxRSAKeyBits {
			return fmt.Errorf("RSA key size %d bits exceeds maximum %d", bits, maxRSAKeyBits)
		}
		if k.E < 3 || k.E%2 == 0 {
			return fmt.Errorf("invalid RSA public exponent %d", k.E)
		}
		return nil
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384():
			return nil
		default:
			return fmt.Errorf("unsupported ECDSA curve %v", k.Curve)
		}
	case ed25519.PublicKey:
		if len(k) != ed25519.PublicKeySize {
			return fmt.Errorf("invalid Ed25519 public key length %d", len(k))
		}
		return nil
	default:
		return fmt.Errorf("unsupported public key type %T", pub)
	}
}

// lintIssuedCertificate verifies RFC 5280 and kOps CA policy invariants before returning a signed cert.
func lintIssuedCertificate(cert *x509.Certificate, req *pki.IssueCertRequest) error {
	if cert == nil {
		return fmt.Errorf("issued certificate is nil")
	}
	if cert.SerialNumber == nil || cert.SerialNumber.Sign() <= 0 {
		return fmt.Errorf("issued certificate has non-positive serial number")
	}
	if cert.IsCA {
		return fmt.Errorf("leaf certificate must not have IsCA=true")
	}
	if !cert.BasicConstraintsValid {
		return fmt.Errorf("issued certificate missing BasicConstraintsValid")
	}
	if cert.Subject.CommonName == "" {
		return fmt.Errorf("issued certificate missing Subject CommonName")
	}
	if cert.Subject.CommonName != req.Subject.CommonName {
		return fmt.Errorf("issued certificate CN %q does not match requested %q", cert.Subject.CommonName, req.Subject.CommonName)
	}
	if !cert.NotAfter.After(cert.NotBefore) {
		return fmt.Errorf("issued certificate NotAfter %v is not after NotBefore %v", cert.NotAfter, cert.NotBefore)
	}
	if !cert.NotAfter.After(time.Now()) {
		return fmt.Errorf("issued certificate is already expired (%v)", cert.NotAfter)
	}
	if cert.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return fmt.Errorf("issued certificate missing KeyUsageDigitalSignature")
	}
	if len(cert.ExtKeyUsage) == 0 {
		return fmt.Errorf("issued certificate missing ExtKeyUsage")
	}
	return nil
}
