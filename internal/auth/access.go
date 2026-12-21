// The gateway enforces per-key permissions, browser origin restrictions and rate limits here.
package auth

import (
	"context"
	"database/sql"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jclement/meridian/internal/httpx"
)

type bucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu        sync.Mutex
	buckets   map[string]bucket
	nextPrune time.Time
}

func (l *limiter) take(id string, rate int, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = make(map[string]bucket)
	}
	if !now.Before(l.nextPrune) {
		for key, item := range l.buckets {
			if now.Sub(item.last) > 2*time.Minute {
				delete(l.buckets, key)
			}
		}
		l.nextPrune = now.Add(time.Minute)
	}
	item, found := l.buckets[id]
	if !found {
		item.tokens = float64(rate)
	}
	if now.Before(item.last) {
		now = item.last
	}
	item.tokens = math.Min(float64(rate), item.tokens+now.Sub(item.last).Seconds()*float64(rate)/60)
	item.last = now
	retry := 0
	if item.tokens >= 1 {
		item.tokens--
	} else {
		retry = int(math.Ceil((1 - item.tokens) * 60 / float64(rate)))
	}
	l.buckets[id] = item
	return retry
}

type accessContext struct{}
type keyCollector struct{}

// WithKeyCollector records the authenticated key for request accounting.
func WithKeyCollector(r *http.Request, record func(int64)) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), keyCollector{}, record))
}

type Identity struct {
	KeyID int64
	Group string
}

// IdentityFrom reports the authenticated key ID, or zero for public requests.
func IdentityFrom(r *http.Request) Identity {
	value, _ := r.Context().Value(accessContext{}).(Identity)
	return value
}

type Access struct {
	Store           Store
	TrustCloudflare bool
	limits          limiter
	lookups         limiter
	cache           accessCache
	used            sync.Map
}

// ClientIP returns the peer IP or a trusted Cloudflare address.
func ClientIP(r *http.Request, trustCloudflare bool) string {
	if trustCloudflare {
		if address := net.ParseIP(r.Header.Get("CF-Connecting-IP")); address != nil {
			return address.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Token finds a key in query, Bearer authorization or X-API-Key order.
func Token(r *http.Request) string {
	if key := r.URL.Query().Get("key"); key != "" {
		return key
	}
	if scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(key)
	}
	return r.Header.Get("X-API-Key")
}

func originOf(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return ""
	}
	return strings.ToLower(parsed.Scheme + "://" + parsed.Host)
}

func browserOrigin(r *http.Request) string {
	if value := r.Header.Get("Origin"); value != "" {
		return originOf(value)
	}
	return originOf(r.Referer())
}

func originAllowed(origin string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if origin == "" {
		return false
	}
	parsed, _ := url.Parse(origin)
	for _, rule := range allowed {
		rule = strings.ToLower(rule)
		if strings.HasPrefix(rule, "*.") {
			if strings.HasSuffix(parsed.Hostname(), rule[1:]) {
				return true
			}
		} else if origin == rule {
			return true
		}
	}
	return false
}

// AllowPublic uses the same IP bucket as the other public groups without loading auth data.
func (a *Access) AllowPublic(w http.ResponseWriter, r *http.Request, rate int) bool {
	return a.allow(w, "ip:"+ClientIP(r, a.TrustCloudflare), rate, time.Now())
}

func (a *Access) allow(w http.ResponseWriter, id string, rate int, now time.Time) bool {
	if retry := a.limits.take(id, rate, now); retry != 0 {
		rateLimited(w, retry, "The request rate exceeded this client's limit.")
		return false
	}
	return true
}

// Guard wraps a public endpoint group with auth and CORS policy.
func (a *Access) Guard(group string, next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		w.Header().Add("Vary", "Authorization")
		w.Header().Add("Vary", "X-API-Key")
		policy, err := a.policy(r)
		if err != nil {
			accessError(w, err)
			return
		}
		if len(policy.Origins) > 0 {
			w = privateResponse{w}
		}
		if !cors(w, r, policy.Origins) {
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		a.authorize(w, r, group, policy, next)
	}
}

func (a *Access) authorize(w http.ResponseWriter, r *http.Request, group string, policy Policy, next http.Handler) {
	now := time.Now()
	rate, id := policy.PublicRate, "ip:"+ClientIP(r, a.TrustCloudflare)
	var key Key
	if token := Token(r); token != "" {
		var err error
		key, err = a.key(r, token)
		switch {
		case MissingKey(err), err == nil && (!*key.Enabled || key.Expires != nil && *key.Expires <= now.Unix()):
			httpx.Error(w, 401, "unauthorized", "Provide an enabled, unexpired API key.")
			return
		case err != nil:
			accessError(w, err)
			return
		}
		if record, ok := r.Context().Value(keyCollector{}).(func(int64)); ok {
			record(key.ID)
		}
		if len(key.Origins) > 0 {
			w = privateResponse{w}
		}
		if !slices.Contains(key.Groups, group) || !originAllowed(browserOrigin(r), key.Origins) {
			httpx.Error(w, 403, "forbidden", "This key cannot access the group from this origin.")
			return
		}
		rate, id = key.RateLimit, "key:"+strconv.FormatInt(key.ID, 10)
	} else if policy.Groups[group] != "public" {
		httpx.Error(w, 401, "unauthorized", "Provide an API key.")
		return
	}
	if !a.allow(w, id, rate, now) {
		return
	}
	if key.ID != 0 {
		a.used.Store(key.ID, now.Unix())
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessContext{}, Identity{KeyID: key.ID, Group: group})))
}

func cors(w http.ResponseWriter, r *http.Request, origins []string) bool {
	if len(origins) == 0 {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else if raw := r.Header.Get("Origin"); raw != "" {
		origin := originOf(raw)
		if !originAllowed(origin, origins) {
			httpx.Error(w, 403, "forbidden", "This browser origin is not allowed.")
			return false
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key")
	w.Header().Set("Access-Control-Expose-Headers", "ETag, Retry-After")
	return true
}

// Cache rules are enforced as headers are written, after the content handler sets its defaults.
type privateResponse struct{ http.ResponseWriter }

func (w privateResponse) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w privateResponse) Write(body []byte) (int, error) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	return w.ResponseWriter.Write(body)
}

func (w privateResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w privateResponse) FlushError() error {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func accessError(w http.ResponseWriter, err error) {
	if retry, ok := err.(lookupLimited); ok {
		rateLimited(w, int(retry), "Too many new authorization lookups from this address.")
		return
	}
	storageError(w, err)
}

func rateLimited(w http.ResponseWriter, retry int, message string) {
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	w.Header().Set("Cache-Control", "no-store")
	httpx.Error(w, 429, "rate_limited", message)
}

// FlushLastUsed periodically records last use without a write for every tile.
func (a *Access) FlushLastUsed(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.flush()
		case <-ctx.Done():
			a.flush()
			return
		}
	}
}

func (a *Access) flush() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.used.Range(func(key, value any) bool {
		_, err := a.Store.DB.ExecContext(ctx, "UPDATE api_keys SET last_used=? WHERE id=? AND deleted=0 AND (last_used IS NULL OR last_used<?)", value, key, value)
		if err == nil {
			a.used.CompareAndDelete(key, value)
		} else {
			slog.Warn("saving key usage", "error", err)
		}
		return ctx.Err() == nil
	})
}

func storageError(w http.ResponseWriter, err error) {
	if err != sql.ErrNoRows {
		slog.Error("reading access settings", "error", err)
	}
	httpx.Error(w, 500, "internal_error", "Access settings could not be read.")
}
