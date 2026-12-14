// Admin sessions are signed server-side and separate from public API credentials.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/mapsrv/internal/httpx"
)

const (
	sessionCookie          = "mapsrv_session"
	sessionLifetime        = 7 * 24 * time.Hour
	loginAttemptsPerMinute = 5
)

type Admin struct {
	store                   Store
	secret                  []byte
	password                [32]byte
	publicOrigin            string
	secure, trustCloudflare bool
	limits                  limiter
}

// NewAdmin loads a persistent signing key and binds the operator session settings.
func NewAdmin(ctx context.Context, store Store, password, configuredSecret, publicURL string, trust bool) (*Admin, error) {
	secret, err := store.SessionSecret(ctx, configuredSecret)
	if err != nil {
		return nil, err
	}
	return &Admin{store: store, secret: secret, password: sha256.Sum256([]byte(password)),
		publicOrigin: originOf(publicURL), secure: strings.HasPrefix(publicURL, "https:"), trustCloudflare: trust}, nil
}

// Register mounts the session, API key and access settings endpoints.
func (a *Admin) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /admin/api/login", a.login)
	mux.HandleFunc("POST /admin/api/logout", a.Require(a.logout))
	mux.HandleFunc("GET /admin/api/session", a.Require(func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, 200, map[string]string{"username": "admin"})
	}))
	mux.HandleFunc("GET /admin/api/keys", a.Require(a.keys))
	mux.HandleFunc("POST /admin/api/keys", a.Require(a.createKey))
	mux.HandleFunc("POST /admin/api/keys/import", a.Require(a.importKeys))
	mux.HandleFunc("PUT /admin/api/keys/{id}", a.Require(a.updateKey))
	mux.HandleFunc("GET /admin/api/access", a.Require(a.getPolicy))
	mux.HandleFunc("PUT /admin/api/access", a.Require(a.savePolicy))
}

// Require protects an admin API handler and rejects cross-origin mutations.
func (a *Admin) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !a.Valid(r) {
			httpx.Error(w, 401, "unauthorized", "Sign in to administer mapsrv.")
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && !a.sameOrigin(r) {
			httpx.Error(w, 403, "forbidden", "Admin mutations must come from the gateway origin.")
			return
		}
		next(w, r)
	}
}

func (a *Admin) sameOrigin(r *http.Request) bool {
	return r.Header.Get("Origin") == "" || browserOrigin(r) == a.publicOrigin
}

// Valid checks the signature and expiry bound to the configured admin password.
func (a *Admin) Valid(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	expires, signature, ok := strings.Cut(cookie.Value, ".")
	deadline, err := strconv.ParseInt(expires, 10, 64)
	if !ok || err != nil || deadline <= time.Now().Unix() {
		return false
	}
	return hmac.Equal([]byte(signature), []byte(a.sign(expires)))
}

func (a *Admin) sign(expires string) string {
	hash := hmac.New(sha256.New, a.secret)
	hash.Write(a.password[:])
	hash.Write([]byte(expires))
	return hex.EncodeToString(hash.Sum(nil))
}

func (a *Admin) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.sameOrigin(r) {
		httpx.Error(w, 403, "forbidden", "Sign in from the gateway origin.")
		return
	}
	ip := ClientIP(r, a.trustCloudflare)
	if retry := a.limits.take(ip, loginAttemptsPerMinute, time.Now()); retry != 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		httpx.Error(w, 429, "rate_limited", "Try signing in again shortly.")
		return
	}
	var input struct{ Username, Password string }
	if !httpx.Decode(w, r, &input) {
		return
	}
	password := sha256.Sum256([]byte(input.Password))
	if subtle.ConstantTimeCompare(password[:], a.password[:]) != 1 || input.Username != "admin" {
		httpx.Error(w, 401, "unauthorized", "Check the admin username and password.")
		return
	}
	a.limits.mu.Lock()
	delete(a.limits.buckets, ip)
	a.limits.mu.Unlock()
	deadline := time.Now().Add(sessionLifetime)
	expires := strconv.FormatInt(deadline.Unix(), 10)
	a.cookie(w, expires+"."+a.sign(expires), deadline, 0)
	httpx.JSON(w, 200, map[string]string{"username": "admin"})
}

func (a *Admin) cookie(w http.ResponseWriter, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/admin", Expires: expires, MaxAge: maxAge,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode})
}

func (a *Admin) logout(w http.ResponseWriter, r *http.Request) {
	a.cookie(w, "", time.Unix(0, 0), -1)
	w.WriteHeader(204)
}

func (a *Admin) keys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.store.ListKeys(r.Context())
	if err != nil {
		adminError(w, err)
		return
	}
	httpx.JSON(w, 200, keys)
}

func (a *Admin) createKey(w http.ResponseWriter, r *http.Request) {
	var input KeyInput
	if !httpx.Decode(w, r, &input) {
		return
	}
	key, token, err := a.store.CreateKey(r.Context(), input)
	if err != nil {
		adminError(w, err)
		return
	}
	httpx.JSON(w, 201, struct {
		Key
		Secret string `json:"secret"`
	}{key, token})
}

func (a *Admin) updateKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		adminError(w, Invalid("Invalid key ID."))
		return
	}
	var input KeyInput
	if !httpx.Decode(w, r, &input) {
		return
	}
	key, err := a.store.UpdateKey(r.Context(), id, input)
	if err != nil {
		adminError(w, err)
		return
	}
	httpx.JSON(w, 200, key)
}

func (a *Admin) getPolicy(w http.ResponseWriter, r *http.Request) {
	policy, err := a.store.Policy(r.Context())
	if err != nil {
		adminError(w, err)
		return
	}
	httpx.JSON(w, 200, policy)
}

func (a *Admin) savePolicy(w http.ResponseWriter, r *http.Request) {
	var policy Policy
	if !httpx.Decode(w, r, &policy) {
		return
	}
	if err := a.store.SavePolicy(r.Context(), policy); err != nil {
		adminError(w, err)
		return
	}
	a.getPolicy(w, r)
}

func adminError(w http.ResponseWriter, err error) {
	var invalid Invalid
	switch {
	case errors.As(err, &invalid):
		httpx.Error(w, 400, "validation_error", invalid.Error())
	case MissingKey(err):
		httpx.Error(w, 404, "not_found", "API key not found.")
	default:
		storageError(w, err)
	}
}
