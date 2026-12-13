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
	"crypto/rand"
	"math/big"
	"net"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	defaultMaxConcurrentBootstraps = 64
	defaultMaxBootstrapQueueWait   = 250 * time.Millisecond
	defaultPerIPBootstrapQPS       = 5.0
	defaultPerIPBootstrapBurst     = 15
	maxTrackedClientIPs            = 10000
	clientIPIdleTTL                = 10 * time.Minute
)

// bootstrapGate implements DAGOR-inspired queuing-delay and concurrency admission control.
// Requests wait up to maxQueueWait for an execution slot; if the queue is saturated or
// waiting exceeds the threshold, excess traffic is shed early with HTTP 429 + Retry-After.
type bootstrapGate struct {
	sem          chan struct{}
	maxQueueWait time.Duration
}

func newBootstrapGate(maxConcurrent int, maxQueueWait time.Duration) *bootstrapGate {
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrentBootstraps
	}
	if maxQueueWait <= 0 {
		maxQueueWait = defaultMaxBootstrapQueueWait
	}
	return &bootstrapGate{
		sem:          make(chan struct{}, maxConcurrent),
		maxQueueWait: maxQueueWait,
	}
}

// Acquire waits up to maxQueueWait for an execution slot.
// When admitted, callers must invoke the returned release function.
func (g *bootstrapGate) Acquire(ctx context.Context) (func(), bool) {
	// Fast path without timer allocation when capacity is immediately available.
	select {
	case g.sem <- struct{}{}:
		return g.release, true
	default:
	}

	timer := time.NewTimer(g.maxQueueWait)
	defer timer.Stop()

	select {
	case g.sem <- struct{}{}:
		return g.release, true
	case <-timer.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func (g *bootstrapGate) release() {
	<-g.sem
}

type ipBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// ipRateLimiter enforces per-source-IP token buckets within a bounded memory footprint.
type ipRateLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*ipBucket
	qps        rate.Limit
	burst      int
	maxEntries int
	idleTTL    time.Duration
	now        func() time.Time
}

func newIPRateLimiter(qps float64, burst int) *ipRateLimiter {
	if qps <= 0 {
		qps = defaultPerIPBootstrapQPS
	}
	if burst <= 0 {
		burst = defaultPerIPBootstrapBurst
	}
	return &ipRateLimiter{
		buckets:    make(map[string]*ipBucket),
		qps:        rate.Limit(qps),
		burst:      burst,
		maxEntries: maxTrackedClientIPs,
		idleTTL:    clientIPIdleTTL,
		now:        time.Now,
	}
}

func (l *ipRateLimiter) Allow(remoteAddr string) bool {
	ip := extractClientIP(remoteAddr)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if b, ok := l.buckets[ip]; ok {
		b.lastSeen = now
		return b.limiter.AllowN(now, 1)
	}

	if len(l.buckets) >= l.maxEntries {
		l.evictLocked(now)
	}

	b := &ipBucket{
		limiter:  rate.NewLimiter(l.qps, l.burst),
		lastSeen: now,
	}
	l.buckets[ip] = b
	return b.limiter.AllowN(now, 1)
}

func (l *ipRateLimiter) evictLocked(now time.Time) {
	cutoff := now.Add(-l.idleTTL)
	for k, b := range l.buckets {
		if b.lastSeen.Before(cutoff) {
			delete(l.buckets, k)
		}
	}
	// If still at capacity (e.g., active IP flood), evict the oldest entry to cap memory.
	if len(l.buckets) >= l.maxEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, b := range l.buckets {
			if first || b.lastSeen.Before(oldestTime) {
				oldestKey = k
				oldestTime = b.lastSeen
				first = false
			}
		}
		if !first {
			delete(l.buckets, oldestKey)
		}
	}
}

func extractClientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// jitteredRetryAfterSeconds returns a randomized Retry-After value in [minSec, maxSec]
// to prevent synchronized retry waves when load shedding triggers.
func jitteredRetryAfterSeconds(minSec, maxSec int) int {
	if maxSec <= minSec {
		return minSec
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxSec-minSec+1)))
	if err != nil {
		return minSec
	}
	return minSec + int(n.Int64())
}
