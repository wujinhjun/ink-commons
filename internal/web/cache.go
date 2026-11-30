//go:build linux || darwin

package web

import (
	"context"
	"sync"
	"time"
)

type snapshot struct {
	status int
	body   []byte
	etag   string
}

type cacheEntry struct {
	done    chan struct{}
	result  snapshot
	expires time.Time
}

type snapshotCache struct {
	mu               sync.Mutex
	entries          map[string]*cacheEntry
	selfCheckUntil   time.Time
	selfCheckRunning bool
}

const selfCheckCooldown = 12 * time.Second

func (c *snapshotCache) beginSelfCheck(now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if wait := c.selfCheckUntil.Sub(now); wait > 0 {
		return wait
	}
	if c.selfCheckRunning {
		return time.Second
	}
	c.selfCheckUntil = now.Add(selfCheckCooldown)
	c.selfCheckRunning = true
	return 0
}

func (c *snapshotCache) finishSelfCheck() {
	c.mu.Lock()
	c.selfCheckRunning = false
	c.mu.Unlock()
}

// Invalidate detaches active reads as well as stored snapshots. A read that
// started before a write cannot re-populate the cache after invalidation.
func (c *snapshotCache) Invalidate() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

func (c *snapshotCache) read(ctx context.Context, key string, ttl time.Duration, load func(context.Context) snapshot) (snapshot, bool) {
	c.mu.Lock()
	entry := c.entries[key]
	now := time.Now()
	if entry == nil || (!entry.expires.IsZero() && !now.Before(entry.expires)) {
		if c.entries == nil {
			c.entries = make(map[string]*cacheEntry)
		}
		for k, previous := range c.entries {
			if !previous.expires.IsZero() && !now.Before(previous.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 256 {
			c.mu.Unlock()
			return makeSnapshot(503, nil, true, "Too many dashboard queries"), true
		}
		entry = &cacheEntry{done: make(chan struct{})}
		c.entries[key] = entry
		// Shared work has its own daemon deadline and survives any one caller
		// closing a tab or disconnecting.
		go c.fill(context.WithoutCancel(ctx), entry, key, ttl, load)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return snapshot{}, false
	case <-entry.done:
		return entry.result, true
	}
}

func (c *snapshotCache) fill(ctx context.Context, entry *cacheEntry, key string, ttl time.Duration, load func(context.Context) snapshot) {
	result := load(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry.result, entry.expires = result, time.Now().Add(ttl)
	if ttl == 0 && c.entries[key] == entry {
		delete(c.entries, key)
	}
	close(entry.done)
}
