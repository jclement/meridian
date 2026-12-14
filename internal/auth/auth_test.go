// Access tests exercise stored secrets, browser scopes, throttling and signed login.
package auth

import (
	"bytes"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jclement/mapsrv/internal/db"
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
	if !regexp.MustCompile("^msk_[A-Za-z0-9]{32}$").MatchString(token) || key.Prefix != token[:8] {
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
	admin, err := NewAdmin(t.Context(), store, "password", "", "https://maps.example.org", false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	admin.Register(mux)
	res := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/admin/api/login", strings.NewReader(`{"username":"admin","password":"password"}`))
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
	changed, err := NewAdmin(t.Context(), store, "new password", "", "https://maps.example.org", false)
	if err != nil || changed.Valid(req) {
		t.Fatalf("changed password did not invalidate the cookie: %v", err)
	}
}
