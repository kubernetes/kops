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
	"container/list"
	"sync"
	"time"
)

const defaultReplayCacheMaxEntries = 10000

type replayEntry struct {
	key       string
	expiresAt time.Time
}

// ReplayCache is a thread-safe bounded TTL cache for rejecting replayed tokens.
type ReplayCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	entries    map[string]*list.Element
	order      *list.List
}

// NewReplayCache creates a new ReplayCache with the given TTL and maximum number of entries.
// If maxEntries <= 0, it defaults to 10000.
func NewReplayCache(ttl time.Duration, maxEntries int) *ReplayCache {
	if maxEntries <= 0 {
		maxEntries = defaultReplayCacheMaxEntries
	}
	return &ReplayCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        time.Now,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
	}
}

// CheckAndMark returns true if key has not been seen within the TTL and marks it as seen.
// It returns false if key is already present and unexpired.
func (r *ReplayCache) CheckAndMark(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()

	// Evict expired entries from the front (oldest first, since all entries share the same TTL).
	for front := r.order.Front(); front != nil; {
		next := front.Next()
		entry := front.Value.(*replayEntry)
		if !now.Before(entry.expiresAt) {
			r.order.Remove(front)
			delete(r.entries, entry.key)
		} else {
			break
		}
		front = next
	}

	if _, exists := r.entries[key]; exists {
		return false
	}

	for len(r.entries) >= r.maxEntries {
		front := r.order.Front()
		if front == nil {
			break
		}
		entry := front.Value.(*replayEntry)
		r.order.Remove(front)
		delete(r.entries, entry.key)
	}

	elem := r.order.PushBack(&replayEntry{
		key:       key,
		expiresAt: now.Add(r.ttl),
	})
	r.entries[key] = elem
	return true
}

// Delete removes key from the cache so a request that failed downstream after verification
// does not permanently burn the token against legitimate retries.
func (r *ReplayCache) Delete(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if elem, exists := r.entries[key]; exists {
		r.order.Remove(elem)
		delete(r.entries, key)
	}
}
