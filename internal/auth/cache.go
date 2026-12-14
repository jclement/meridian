// Short-lived authorization caches keep hot tile traffic off SQLite and bound miss storage.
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
	keys          map[[sha256.Size]byte]cachedKey
	revision      uint64
}

type lookupLimited int

func (lookupLimited) Error() string { return "too many uncached authorization lookups" }

func (a *Access) policy(r *http.Request) (Policy, error) {
	a.cache.mu.Lock()
	defer a.cache.mu.Unlock()
	if now := time.Now(); now.Before(a.cache.policyExpires) {
		return a.cache.policy, nil
	}
	if retry := a.lookups.take(ClientIP(r, a.TrustCloudflare), lookupRate, time.Now()); retry != 0 {
		return Policy{}, lookupLimited(retry)
	}
	policy, err := a.Store.Policy(r.Context())
	if err == nil {
		a.cache.policy, a.cache.policyExpires = policy, time.Now().Add(policyTTL)
	}
	return policy, err
}

func (a *Access) key(r *http.Request, token string) (Key, error) {
	if len(token) != 36 || !strings.HasPrefix(token, "msk_") {
		return Key{}, sql.ErrNoRows
	}
	hash := sha256.Sum256([]byte(token))
	now := time.Now()
	a.cache.mu.Lock()
	cached, found := a.cache.keys[hash]
	revision := a.cache.revision
	a.cache.mu.Unlock()
	if found && now.Before(cached.expires) {
		return cached.key, cached.err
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

// TilesPublic reads the same cached policy used by the public tile routes.
func (a *Access) TilesPublic(r *http.Request) bool {
	policy, err := a.policy(r)
	return err == nil && policy.Groups["tiles"] == "public"
}
