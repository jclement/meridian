// Short-lived authorization caches avoid repeated policy and key metadata lookups.
package auth

import (
	"crypto/sha256"
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	policyTTL     = 5 * time.Second
	keyTTL        = 10 * time.Second
	maxCachedKeys = 8192
	lookupRate    = 120
)

type cachedKey struct {
	key     Key
	err     error
	expires time.Time
}

type accessCache struct {
	mu            sync.Mutex
	policy        Policy
	policyExpires time.Time
	policyRefresh chan struct{}
	keys          map[[sha256.Size]byte]cachedKey
	revision      uint64
}

type lookupLimited int

func (lookupLimited) Error() string { return "too many uncached authorization lookups" }

func (a *Access) policy(r *http.Request) (Policy, error) {
	ctx := r.Context()
	for {
		a.cache.mu.Lock()
		if time.Now().Before(a.cache.policyExpires) {
			policy := a.cache.policy
			a.cache.mu.Unlock()
			return policy, nil
		}
		if refreshing := a.cache.policyRefresh; refreshing != nil {
			a.cache.mu.Unlock()
			select {
			case <-refreshing:
				continue
			case <-ctx.Done():
				return Policy{}, ctx.Err()
			}
		}
		refreshing := make(chan struct{})
		a.cache.policyRefresh = refreshing
		revision := a.cache.revision
		a.cache.mu.Unlock()

		// One shared refresh is independent of the caller's key lookup budget.
		policy, err := a.Store.Policy(ctx)

		a.cache.mu.Lock()
		current := a.cache.revision == revision
		if err == nil && current {
			a.cache.policy, a.cache.policyExpires = policy, time.Now().Add(policyTTL)
		}
		a.cache.policyRefresh = nil
		close(refreshing)
		a.cache.mu.Unlock()
		if err != nil || current {
			return policy, err
		}
		// An admin edit invalidated the snapshot while SQLite was reading it.
	}
}

func (a *Access) key(r *http.Request, token string) (Key, error) {
	if len(token) != 36 || !strings.HasPrefix(token, "mrd_") {
		return Key{}, sql.ErrNoRows
	}
	hash := sha256.Sum256([]byte(token))
	now := time.Now()
	a.cache.mu.Lock()
	cached, found := a.cache.keys[hash]
	revision := a.cache.revision
	a.cache.mu.Unlock()
	if found && now.Before(cached.expires) {
		if cached.err != nil {
			return Key{}, cached.err
		}
		// An operator can delete a key from another process. Check the row by
		// ID even when its metadata is cached.
		exists, err := a.Store.keyExists(r.Context(), cached.key.ID)
		if err != nil {
			return Key{}, err
		}
		if exists {
			return cached.key, nil
		}
		a.cacheKey(hash, cachedKey{err: sql.ErrNoRows, expires: cached.expires}, revision)
		return Key{}, sql.ErrNoRows
	}
	if retry := a.lookups.take(ClientIP(r, a.TrustCloudflare), lookupRate, now); retry != 0 {
		return Key{}, lookupLimited(retry)
	}
	key, err := a.Store.keyByHash(r.Context(), hash)
	if err == nil || MissingKey(err) {
		a.cacheKey(hash, cachedKey{key, err, now.Add(keyTTL)}, revision)
	}
	return key, err
}

func (a *Access) cacheKey(hash [sha256.Size]byte, entry cachedKey, revision uint64) {
	a.cache.mu.Lock()
	defer a.cache.mu.Unlock()
	if revision != a.cache.revision {
		return
	}
	if a.cache.keys == nil {
		a.cache.keys = make(map[[sha256.Size]byte]cachedKey)
	}
	if len(a.cache.keys) >= maxCachedKeys {
		now := time.Now()
		for id, item := range a.cache.keys {
			if !now.Before(item.expires) {
				delete(a.cache.keys, id)
			}
		}
		if len(a.cache.keys) >= maxCachedKeys {
			return
		}
	}
	a.cache.keys[hash] = entry
}

func (a *Access) invalidate() {
	a.cache.mu.Lock()
	defer a.cache.mu.Unlock()
	a.cache.policyExpires = time.Time{}
	a.cache.revision++
	clear(a.cache.keys)
}
