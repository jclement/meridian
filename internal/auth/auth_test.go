// Access tests exercise stored secrets, browser scopes, throttling and signed login.
package auth

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
)

func testStore(t *testing.T) Store {
	t.Helper()
	database, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return Store{DB: database}
}

func TestKeyAccess(t *testing.T) {
	store := testStore(t)
	key, token, err := store.CreateKey(t.Context(), KeyInput{Name: "test key", Groups: []string{"tiles"}, Origins: []string{"*.example.org"}, RateLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("^mrd_[A-Za-z0-9]{32}$").MatchString(token) || key.Prefix != token[:8] {
		t.Fatalf("bad key or prefix: %q %q", token, key.Prefix)
	}
	var hash []byte
	expected := sha256.Sum256([]byte(token))
	if err := store.DB.QueryRow("SELECT hash FROM api_keys").Scan(&hash); err != nil || !bytes.Equal(hash, expected[:]) {
		t.Fatalf("stored hash: %x, %v", hash, err)
	}
	access := &Access{Store: store}
	for _, test := range []struct {
		token, origin, group string
		status               int
	}{
		{"", "", "tiles", 401},
		{token, "https://example.org", "tiles", 403},
		{token, "https://maps.example.org", "routing", 403},
		{token, "https://maps.example.org", "tiles", 204},
		{token, "https://maps.example.org", "tiles", 429},
	} {
		req := httptest.NewRequest("GET", "/tiles/test", nil)
		req.Header.Set("X-API-Key", test.token)
		req.Header.Set("Origin", test.origin)
		res := httptest.NewRecorder()
		access.Guard(test.group, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IdentityFrom(r).KeyID != key.ID {
				t.Error("missing key identity")
			}
			w.WriteHeader(204)
		}))(res, req)
		if res.Code != test.status {
			t.Errorf("%s %s: got %d want %d", test.group, test.origin, res.Code, test.status)
		}
		if res.Code == 429 && res.Header().Get("Retry-After") == "" {
			t.Error("missing Retry-After")
		}
	}
}

func TestAdminLogin(t *testing.T) {
	store := testStore(t)
	admin, err := NewAdmin(t.Context(), store, "a-test-password-123", "", "https://maps.example.org", false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	admin.Register(mux, nil)
	res := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/admin/api/login", strings.NewReader(`{"username":"admin","password":"a-test-password-123"}`))
	mux.ServeHTTP(res, req)
	cookies := res.Result().Cookies()
	if res.Code != 200 || len(cookies) != 1 {
		t.Fatalf("login response %d %s", res.Code, res.Body.String())
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("bad cookie flags: %+v", cookie)
	}
	req = httptest.NewRequest("GET", "/admin/api/session", nil)
	req.AddCookie(cookie)
	if !admin.Valid(req) {
		t.Fatal("valid cookie rejected")
	}
	changed, err := NewAdmin(t.Context(), store, "new-test-password-123", "", "https://maps.example.org", false)
	if err != nil || changed.Valid(req) {
		t.Fatalf("changed password did not invalidate the cookie: %v", err)
	}
}

func TestAdminDeleteKey(t *testing.T) {
	store := testStore(t)
	key, token, err := store.CreateKey(t.Context(), KeyInput{Name: "test key", Groups: []string{"tiles"}})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://maps.example.org"
	operator, err := NewAdmin(t.Context(), store, "a-test-password-123", "", origin, false)
	if err != nil {
		t.Fatal(err)
	}
	access := &Access{Store: store}
	mux := http.NewServeMux()
	operator.Register(mux, access)
	mux.HandleFunc("GET /tiles/test", access.Guard("tiles", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest("POST", "/admin/api/login", strings.NewReader(`{"username":"admin","password":"a-test-password-123"}`)))
	cookies := response.Result().Cookies()
	if response.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("login = %d, %s", response.Code, response.Body.String())
	}
	keyPath := fmt.Sprintf("/admin/api/keys/%d", key.ID)
	for _, step := range []struct {
		method, path, origin string
		session              bool
		status               int
	}{
		{"GET", "/tiles/test", "", false, 204},
		{"DELETE", keyPath, origin, false, 401},
		{"DELETE", keyPath, "https://unrelated.example.org", true, 403},
		{"DELETE", keyPath + "0", origin, true, 404},
		{"GET", "/tiles/test", "", false, 204},
		{"DELETE", keyPath, origin, true, 204},
		{"GET", "/tiles/test", "", false, 401},
		{"DELETE", keyPath, origin, true, 404},
		{"PUT", keyPath, origin, true, 404},
	} {
		req := httptest.NewRequest(step.method, step.path, strings.NewReader(`{"name":"restored","groups":["tiles"]}`))
		req.Header.Set("X-API-Key", token)
		req.Header.Set("Origin", step.origin)
		if step.session {
			req.AddCookie(cookies[0])
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != step.status {
			t.Fatalf("%s %s = %d, want %d: %s", step.method, step.path, res.Code, step.status, res.Body.String())
		}
	}
	access.flush()
	var deleted bool
	var lastUsed *int64
	if err := store.DB.QueryRow("SELECT deleted,last_used FROM api_keys WHERE id=?", key.ID).Scan(&deleted, &lastUsed); err != nil || !deleted || lastUsed != nil {
		t.Fatalf("deleted row after flushing last use: deleted=%t last_used=%v err=%v", deleted, lastUsed, err)
	}
}

func TestKeyImportPreviewAndCreate(t *testing.T) {
	store := testStore(t)
	operator, err := NewAdmin(t.Context(), store, "a-test-password-123", "", "http://localhost:8080", false)
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"format":"csv","content":"Name,Groups,Requests per minute\nNew key,tiles,42","dry_run":%s}`
	for _, phase := range []struct {
		dryRun                string
		expectedStatus, count int
	}{{"true", 200, 0}, {"false", 201, 1}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/admin/api/keys/import", strings.NewReader(fmt.Sprintf(payload, phase.dryRun)))
		operator.importKeys(w, r)
		keys, err := store.ListKeys(t.Context())
		if err != nil || len(keys) != phase.count || w.Code != phase.expectedStatus {
			t.Fatalf("import returned %d, keys %d: %s, %v", w.Code, len(keys), w.Body.String(), err)
		}
		if strings.Contains(w.Body.String(), `"secret"`) != (phase.count != 0) {
			t.Fatalf("preview secret result: %s", w.Body.String())
		}
	}
}

func TestCacheAndPreLookupLimit(t *testing.T) {
	store := testStore(t)
	access := &Access{Store: store}
	handler := access.Guard("tiles", http.NotFoundHandler())
	call := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/tiles", nil)
		req.Header.Set("X-API-Key", key)
		res := httptest.NewRecorder()
		handler(res, req)
		return res
	}
	token := fmt.Sprintf("mrd_%032d", 0)
	if got := call(token).Code; got != 401 {
		t.Fatalf("first missing key = %d", got)
	}
	for range 2 * lookupRate {
		if got := call(token).Code; got != 401 {
			t.Fatalf("negative cache consumed lookup allowance: %d", got)
		}
	}
	for i := 1; i < lookupRate; i++ {
		if got := call(fmt.Sprintf("mrd_%032d", i)).Code; got != 401 {
			t.Fatalf("uncached invalid key = %d", got)
		}
	}
	blocked := call(fmt.Sprintf("mrd_%032d", lookupRate))
	if blocked.Code != 429 || blocked.Header().Get("Retry-After") == "" {
		t.Fatalf("uncached request was not limited: %d", blocked.Code)
	}
}

func TestCORSAndCacheability(t *testing.T) {
	store := testStore(t)
	access := &Access{Store: store}
	_, plain, err := store.CreateKey(t.Context(), KeyInput{Name: "plain", Groups: []string{"tiles"}})
	if err != nil {
		t.Fatal(err)
	}
	_, scoped, err := store.CreateKey(t.Context(), KeyInput{Name: "scoped", Groups: []string{"tiles"}, Origins: []string{"https://app.example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	handler := access.Guard("tiles", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(204)
	}))
	call := func(method, key, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/tiles?key="+key, nil)
		req.Header.Set("Origin", origin)
		res := httptest.NewRecorder()
		handler(res, req)
		return res
	}
	for _, origin := range []string{"", "https://app.example.org", "https://other.example.org"} {
		res := call("GET", plain, origin)
		if res.Code != 204 || res.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.HasPrefix(res.Header().Get("Cache-Control"), "public") {
			t.Fatalf("unrestricted CORS for %q: %d %v", origin, res.Code, res.Header())
		}
	}
	const permitted = "https://app.example.org"
	if res := call("GET", scoped, permitted); res.Code != 204 || res.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("scoped key response cacheable: %d %v", res.Code, res.Header())
	}
	policy, err := store.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	policy.Origins = []string{permitted}
	if err := store.SavePolicy(t.Context(), policy); err != nil {
		t.Fatal(err)
	}
	access.invalidate()
	for _, method := range []string{"GET", "OPTIONS"} {
		res := call(method, plain, permitted)
		if res.Code != 204 || res.Header().Get("Access-Control-Allow-Origin") != permitted || res.Header().Get("Cloudflare-CDN-Cache-Control") != "no-store" {
			t.Fatalf("origin-based policy was cacheable: %d %v", res.Code, res.Header())
		}
	}
}

func TestLoginGlobalLimitAndServerSideLogout(t *testing.T) {
	store := testStore(t)
	if _, err := NewAdmin(t.Context(), store, "short", "", "http://localhost:8080", true); err == nil {
		t.Fatal("short password accepted")
	}
	operator, err := NewAdmin(t.Context(), store, "a-test-password-123", "", "http://localhost:8080", true)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	operator.Register(mux, nil)
	login := func(ip, password string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/admin/api/login", strings.NewReader(fmt.Sprintf(`{"username":"admin","password":%q}`, password)))
		req.Header.Set("CF-Connecting-IP", ip)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	res := login("192.0.2.1", "a-test-password-123")
	if res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	cookie := res.Result().Cookies()[0]
	logout := httptest.NewRequest("POST", "/admin/api/logout", nil)
	logout.AddCookie(cookie)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, logout)
	if res.Code != 204 || operator.Valid(logout) {
		t.Fatalf("logout left the old cookie valid: %d", res.Code)
	}
	for i := 0; i < globalLoginAttemptsPerMinute; i++ {
		if res := login(fmt.Sprintf("192.0.2.%d", i+2), "wrong"); res.Code != 401 {
			t.Fatalf("attempt %d got %d", i, res.Code)
		}
	}
	if res := login("192.0.2.200", "wrong"); res.Code != 429 {
		t.Fatalf("distributed login attempts reached validation: %d", res.Code)
	}
}

func TestPolicyRefreshDoesNotConsumeLookupBudget(t *testing.T) {
	access := &Access{Store: testStore(t)}
	req := httptest.NewRequest("GET", "/tiles", nil).WithContext(t.Context())
	if _, err := access.policy(req); err != nil {
		t.Fatal(err)
	}
	access.cache.policyExpires = time.Time{}
	ip := ClientIP(req, false)
	// Keep the bucket empty for the entire test, even if the scheduler pauses.
	now := time.Now().Add(time.Minute)
	for range lookupRate {
		access.lookups.take(ip, lookupRate, now)
	}
	if _, err := access.policy(req); err != nil {
		t.Fatalf("policy refresh required a key lookup token: %v", err)
	}
	if retry := access.lookups.take(ip, lookupRate, now); retry == 0 {
		t.Fatal("policy refresh changed the exhausted key lookup budget")
	}
}

func TestPolicyRefreshLeavesCachedMissesAvailable(t *testing.T) {
	store := testStore(t)
	access := &Access{Store: store}
	token := fmt.Sprintf("mrd_%032d", 0)
	req := httptest.NewRequest("GET", "/tiles", nil).WithContext(t.Context())
	if _, err := access.key(req, token); !MissingKey(err) {
		t.Fatalf("caching missing key: %v", err)
	}
	// The test store allows one connection. Occupy it to block SQLite during refresh.
	// A cached miss can still return while a positive hit needs a revocation check.
	connection, err := store.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	refreshDone := make(chan error, 1)
	go func() { _, err := access.policy(req); refreshDone <- err }()
	deadline := time.After(2 * time.Second)
	for {
		if access.cache.mu.TryLock() {
			refreshing := access.cache.policyRefresh != nil
			access.cache.mu.Unlock()
			if refreshing {
				break
			}
		}
		select {
		case <-deadline:
			t.Fatal("policy query did not start with the cache mutex released")
		case <-time.After(time.Millisecond):
		}
	}
	cachedDone := make(chan error, 1)
	go func() { _, err := access.key(req, token); cachedDone <- err }()
	select {
	case err := <-cachedDone:
		if !MissingKey(err) {
			t.Fatalf("cached miss: %v", err)
		}
	case <-deadline:
		t.Fatal("cached miss was blocked by the policy query")
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-refreshDone; err != nil {
		t.Fatal(err)
	}
}
