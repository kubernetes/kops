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

package bootstrap

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReplayCacheBasicAndExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := NewReplayCache(10*time.Second, 100)
	cache.now = func() time.Time { return now }

	if !cache.CheckAndMark("token-1") {
		t.Fatal("expected first CheckAndMark to return true")
	}
	if cache.CheckAndMark("token-1") {
		t.Fatal("expected replay within TTL to return false")
	}

	now = now.Add(9 * time.Second)
	if cache.CheckAndMark("token-1") {
		t.Fatal("expected replay before TTL expiry to return false")
	}

	now = now.Add(1 * time.Second)
	if !cache.CheckAndMark("token-1") {
		t.Fatal("expected token after TTL expiry to return true")
	}
}

func TestReplayCacheMaxEntries(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := NewReplayCache(10*time.Minute, 2)
	cache.now = func() time.Time { return now }

	if !cache.CheckAndMark("k1") {
		t.Fatal("expected k1 fresh")
	}
	if !cache.CheckAndMark("k2") {
		t.Fatal("expected k2 fresh")
	}
	// Adding k3 should evict oldest entry k1.
	if !cache.CheckAndMark("k3") {
		t.Fatal("expected k3 fresh")
	}
	if cache.CheckAndMark("k2") {
		t.Fatal("expected k2 to still be cached")
	}
	if cache.CheckAndMark("k3") {
		t.Fatal("expected k3 to still be cached")
	}
	if !cache.CheckAndMark("k1") {
		t.Fatal("expected evicted k1 to be accepted again")
	}
}

func TestReplayCacheDefaultMaxEntries(t *testing.T) {
	cache := NewReplayCache(time.Minute, 0)
	if cache.maxEntries != defaultReplayCacheMaxEntries {
		t.Fatalf("expected default maxEntries %d, got %d", defaultReplayCacheMaxEntries, cache.maxEntries)
	}
}

func TestReplayCacheConcurrent(t *testing.T) {
	cache := NewReplayCache(time.Minute, 1000)

	var accepted atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cache.CheckAndMark("shared-key") {
				accepted.Add(1)
			}
			for j := range 20 {
				cache.CheckAndMark(fmt.Sprintf("key-%d", j))
			}
		}()
	}
	wg.Wait()

	if got := accepted.Load(); got != 1 {
		t.Fatalf("expected exactly 1 acceptance for shared-key, got %d", got)
	}
}

func TestReplayCacheDeleteRollback(t *testing.T) {
	cache := NewReplayCache(10*time.Minute, 100)
	if !cache.CheckAndMark("k-retry") {
		t.Fatal("expected initial CheckAndMark to succeed")
	}
	if cache.CheckAndMark("k-retry") {
		t.Fatal("expected duplicate while reserved to fail")
	}
	cache.Delete("k-retry")
	if !cache.CheckAndMark("k-retry") {
		t.Fatal("expected CheckAndMark after Delete rollback to succeed")
	}
}
