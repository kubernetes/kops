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

package controllers

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	defaultMaxConcurrentReconciles = 10
	defaultReconcileTimeout        = 30 * time.Second
	defaultCloudAPIRateLimitQPS    = 20.0
	defaultCloudAPIRateLimitBurst  = 40
)

// ReconcilerOptions tunes concurrency, timeouts, and external cloud API backpressure.
type ReconcilerOptions struct {
	MaxConcurrentReconciles int
	ReconcileTimeout        time.Duration
	CloudAPIGate            *CloudAPIGate
}

func (o ReconcilerOptions) withDefaults() ReconcilerOptions {
	if o.MaxConcurrentReconciles <= 0 {
		o.MaxConcurrentReconciles = defaultMaxConcurrentReconciles
	}
	if o.ReconcileTimeout <= 0 {
		o.ReconcileTimeout = defaultReconcileTimeout
	}
	if o.CloudAPIGate == nil {
		o.CloudAPIGate = NewCloudAPIGate(defaultCloudAPIRateLimitQPS, defaultCloudAPIRateLimitBurst)
	}
	return o
}

// CloudAPIGate implements worker-side admission control for rate-limited external cloud APIs.
// When the token bucket is depleted, Admit cancels its reservation and returns the refill delay
// so the reconciler immediately releases its worker slot via ctrl.Result{RequeueAfter: delay}.
type CloudAPIGate struct {
	limiter *rate.Limiter
}

// NewCloudAPIGate constructs a token-bucket admission gate for external cloud API calls.
func NewCloudAPIGate(qps float64, burst int) *CloudAPIGate {
	if qps <= 0 {
		qps = defaultCloudAPIRateLimitQPS
	}
	if burst <= 0 {
		burst = defaultCloudAPIRateLimitBurst
	}
	return &CloudAPIGate{
		limiter: rate.NewLimiter(rate.Limit(qps), burst),
	}
}

// Admit checks whether an external cloud API call may proceed immediately.
// On deny, it frees the reservation and returns (refillDelay, false).
func (g *CloudAPIGate) Admit() (time.Duration, bool) {
	if g == nil || g.limiter == nil {
		return 0, true
	}
	res := g.limiter.Reserve()
	if !res.OK() {
		return time.Second, false
	}
	delay := res.Delay()
	if delay > 0 {
		res.Cancel()
		return delay, false
	}
	return 0, true
}

// parseAWSProviderID safely extracts the EC2 instance ID from providerIDs such as
// "aws:///eu-central-1a/i-07577a7bcf3e576f2" without panicking on malformed input.
func parseAWSProviderID(providerID string) (string, error) {
	if !strings.HasPrefix(providerID, "aws://") {
		return "", fmt.Errorf("unexpected AWS providerID scheme in %q", providerID)
	}
	providerURL, err := url.Parse(providerID)
	if err != nil {
		return "", fmt.Errorf("parsing providerID %q: %w", providerID, err)
	}
	tokens := strings.Split(strings.Trim(providerURL.Path, "/"), "/")
	if len(tokens) < 2 || tokens[len(tokens)-1] == "" {
		return "", fmt.Errorf("unexpected format for AWS providerID %q", providerID)
	}
	return tokens[len(tokens)-1], nil
}

// parseGCEProviderID safely extracts (project, zone, instanceID) from providerIDs such as
// "gce://example-project-id/us-west2-a/instance-id".
func parseGCEProviderID(providerID string) (project, zone, instanceID string, err error) {
	if !strings.HasPrefix(providerID, "gce://") {
		return "", "", "", fmt.Errorf("unexpected GCE providerID scheme in %q", providerID)
	}
	providerURL, err := url.Parse(providerID)
	if err != nil {
		return "", "", "", fmt.Errorf("parsing providerID %q: %w", providerID, err)
	}
	tokens := strings.Split(strings.Trim(providerURL.Path, "/"), "/")
	if len(tokens) != 2 {
		return "", "", "", fmt.Errorf("unexpected format for GCE providerID %q", providerID)
	}
	project = providerURL.Host
	zone = tokens[0]
	instanceID = tokens[1]
	if project == "" || zone == "" || instanceID == "" {
		return "", "", "", fmt.Errorf("unexpected format for GCE providerID %q", providerID)
	}
	return project, zone, instanceID, nil
}
