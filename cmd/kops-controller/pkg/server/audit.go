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
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"k8s.io/klog/v2"
)

// auditEvent represents a structured security audit record for authentication decisions
// and certificate issuance. Secrets, tokens, and challenge material must never be included.
type auditEvent struct {
	Timestamp     string   `json:"timestamp"`
	RequestID     string   `json:"requestId"`
	Event         string   `json:"event"`
	Outcome       string   `json:"outcome"`
	Reason        string   `json:"reason,omitempty"`
	RemoteAddr    string   `json:"remoteAddr,omitempty"`
	NodeName      string   `json:"nodeName,omitempty"`
	InstanceGroup string   `json:"instanceGroup,omitempty"`
	CertName      string   `json:"certName,omitempty"`
	Signer        string   `json:"signer,omitempty"`
	KeypairID     string   `json:"keypairId,omitempty"`
	Serial        string   `json:"serial,omitempty"`
	Subject       string   `json:"subject,omitempty"`
	NotAfter      string   `json:"notAfter,omitempty"`
	SANs          []string `json:"sans,omitempty"`
}

func emitAuditEvent(ev auditEvent) {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(ev)
	if err != nil {
		klog.Warningf("failed to marshal audit event: %v", err)
		return
	}
	klog.Infof("AUDIT %s", string(b))
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-fallback"
	}
	return hex.EncodeToString(b[:])
}
