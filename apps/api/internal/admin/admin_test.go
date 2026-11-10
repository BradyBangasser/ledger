package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/api"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

// TestAdminFlow drives the UI end to end: sign in, create an app and a scoped, expiring key,
// then expire, renew, re-scope and revoke it, checking the API's response each time.
func TestAdminFlow(t *testing.T) {
	st := store.New(testdb.New(t))
	adm, err := New(st, Config{Password: "hunter2", SessionKey: []byte("k"), BusinessName: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	adm.failDelay = 0
	mux := http.NewServeMux()
	adm.Register(mux)
	api.New(st, st, "http://ledger.test").Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}

	post := func(path string, form url.Values) (*http.Response, string) {
		t.Helper()
		resp, err := c.PostForm(srv.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := c.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	me := func(key string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+"/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}

	// Signed out: bounced to login.
	if resp, _ := get("/admin/apps"); !strings.HasSuffix(resp.Request.URL.Path, "/admin/login") {
		t.Fatalf("expected login redirect, landed on %s", resp.Request.URL)
	}
	if resp, _ := post("/admin/login", url.Values{"password": {"wrong"}}); resp.StatusCode != 401 {
		t.Fatalf("wrong password: status %d", resp.StatusCode)
	}
	if resp, body := post("/admin/login", url.Values{"password": {"hunter2"}}); resp.StatusCode != 200 || !strings.Contains(body, "New app") {
		t.Fatalf("login: status %d", resp.StatusCode)
	}

	// Create an app.
	resp, body := post("/admin/apps", url.Values{"name": {"boozasser"}, "webhook_url": {"https://booz.example/hook"}})
	if resp.StatusCode != 200 || !strings.Contains(body, "App created") {
		t.Fatalf("create app: %d", resp.StatusCode)
	}
	appPath := resp.Request.URL.Path
	if resp, body := post("/admin/apps", url.Values{"name": {"boozasser"}}); resp.StatusCode != 422 || !strings.Contains(body, "already exists") {
		t.Fatalf("duplicate app: %d", resp.StatusCode)
	}

	// Validation: scopes are required.
	if resp, body := post(appPath+"/keys", url.Values{"name": {"prod"}, "expires": {"30d"}}); resp.StatusCode != 422 || !strings.Contains(body, "at least one scope") {
		t.Fatalf("key without scopes: %d", resp.StatusCode)
	}

	// Create a key scoped to reading invoices, expiring in 30 days.
	resp, body = post(appPath+"/keys", url.Values{"name": {"prod"}, "scopes": {"invoices:read", "clients:read"}, "expires": {"30d"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create key: %d", resp.StatusCode)
	}
	key := regexp.MustCompile(`ldg_[A-Za-z0-9_-]{43}`).FindString(body)
	if key == "" {
		t.Fatal("plaintext key not shown")
	}
	status, info := me(key)
	if status != 200 || info["expires_at"] == nil {
		t.Fatalf("me: %d %v", status, info)
	}
	if scopes := info["scopes"].([]any); len(scopes) != 2 {
		t.Fatalf("scopes: %v", scopes)
	}

	// The app page lists the key without exposing it.
	_, body = get(appPath)
	if !strings.Contains(body, key[:12]) || strings.Contains(body, key) {
		t.Fatal("app page should show the key prefix only")
	}

	keys, _ := st.ListKeys(t.Context(), strings.TrimPrefix(appPath, "/admin/apps/"))
	keyPath := appPath + "/keys/" + keys[0].ID

	// Expire now, then renew to a specific date with a different scope.
	post(keyPath, url.Values{"name": {"prod"}, "scopes": {"invoices:read"}, "expires": {"now"}})
	if status, info := me(key); status != 401 || info["error"] != "api_key_expired" {
		t.Fatalf("after expire: %d %v", status, info)
	}
	date := time.Now().UTC().AddDate(0, 2, 0).Format("2006-01-02")
	if resp, _ := post(keyPath, url.Values{"name": {"prod v2"}, "scopes": {"invoices:write"}, "expires": {"date"}, "expires_on": {date}}); resp.StatusCode != 200 {
		t.Fatalf("renew: %d", resp.StatusCode)
	}
	status, info = me(key)
	if status != 200 || !strings.HasPrefix(info["expires_at"].(string), date+"T23:59:59") {
		t.Fatalf("after renew: %d %v", status, info)
	}
	if scopes := info["scopes"].([]any); len(scopes) != 1 || scopes[0] != "invoices:write" {
		t.Fatalf("scopes after edit: %v", scopes)
	}
	if resp, body := post(keyPath, url.Values{"name": {"prod"}, "scopes": {"invoices:read"}, "expires": {"date"}, "expires_on": {"2001-01-01"}}); resp.StatusCode != 422 || !strings.Contains(body, "in the future") {
		t.Fatalf("past date: %d", resp.StatusCode)
	}

	// Disable / enable the app.
	post(appPath+"/disable", nil)
	if status, info := me(key); status != 401 || info["error"] != "app_disabled" {
		t.Fatalf("disabled: %d %v", status, info)
	}
	post(appPath+"/enable", nil)
	if status, _ := me(key); status != 200 {
		t.Fatalf("re-enabled: %d", status)
	}

	// Rotate the webhook secret.
	before, _ := st.GetApp(t.Context(), keys[0].AppID)
	post(appPath+"/webhook-secret", nil)
	after, _ := st.GetApp(t.Context(), keys[0].AppID)
	if before.WebhookSecret == after.WebhookSecret {
		t.Fatal("webhook secret not rotated")
	}

	// Revoke; revoked keys can't be edited back to life.
	post(keyPath+"/revoke", nil)
	if status, info := me(key); status != 401 || info["error"] != "api_key_revoked" {
		t.Fatalf("revoked: %d %v", status, info)
	}
	if resp, _ := post(keyPath, url.Values{"name": {"prod"}, "scopes": {"invoices:read"}, "expires": {"never"}}); resp.StatusCode != 422 {
		t.Fatalf("editing revoked key: %d", resp.StatusCode)
	}

	// Cross-site form posts are rejected even with a valid session.
	req, _ := http.NewRequest("POST", srv.URL+appPath+"/disable", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site post: %d", resp.StatusCode)
	}

	// Signing out ends the session.
	post("/admin/logout", nil)
	if resp, _ := get("/admin/apps"); !strings.HasSuffix(resp.Request.URL.Path, "/admin/login") {
		t.Fatal("still signed in after logout")
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/admin/apps/x":     "/admin/apps/x",
		"https://evil.com":  "/admin/apps",
		"//evil.com/admin/": "/admin/apps",
		"/admin/\\evil.com": "/admin/apps",
		"":                  "/admin/apps",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionTamperAndExpiry(t *testing.T) {
	now := time.Now()
	s := &sessions{key: []byte("secret"), ttl: time.Hour, now: func() time.Time { return now }}
	rec := httptest.NewRecorder()
	s.issue(rec)
	cookie := rec.Result().Cookies()[0]

	req := httptest.NewRequest("GET", "/admin/apps", nil)
	req.AddCookie(cookie)
	if !s.valid(req) {
		t.Fatal("fresh session should be valid")
	}

	tampered := *cookie
	tampered.Value = "9999999999." + strings.SplitN(cookie.Value, ".", 2)[1]
	req = httptest.NewRequest("GET", "/admin/apps", nil)
	req.AddCookie(&tampered)
	if s.valid(req) {
		t.Fatal("tampered session accepted")
	}

	s.now = func() time.Time { return now.Add(2 * time.Hour) }
	req = httptest.NewRequest("GET", "/admin/apps", nil)
	req.AddCookie(cookie)
	if s.valid(req) {
		t.Fatal("expired session accepted")
	}
}
