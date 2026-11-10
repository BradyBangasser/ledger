package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/store"
)

type fakeAuth map[string]error

func (f fakeAuth) Authenticate(_ context.Context, key string) (store.Principal, error) {
	err, ok := f[key]
	if !ok {
		return store.Principal{}, store.ErrKeyInvalid
	}
	return store.Principal{AppID: "a", Scopes: []string{"invoices:read"}}, err
}

func TestAuthed(t *testing.T) {
	a := New(fakeAuth{"good": nil, "old": store.ErrKeyExpired, "gone": store.ErrKeyRevoked, "off": store.ErrAppDisabled}, nil, "")
	ok := func(w http.ResponseWriter, r *http.Request, p store.Principal) { w.WriteHeader(http.StatusNoContent) }

	cases := []struct {
		name, auth, scope string
		status            int
		code              string
	}{
		{"no header", "", "", 401, "missing_api_key"},
		{"unknown", "Bearer nope", "", 401, "invalid_api_key"},
		{"expired", "Bearer old", "", 401, "api_key_expired"},
		{"revoked", "Bearer gone", "", 401, "api_key_revoked"},
		{"app disabled", "Bearer off", "", 401, "app_disabled"},
		{"wrong scope", "Bearer good", "invoices:write", 403, "insufficient_scope"},
		{"right scope", "Bearer good", "invoices:read", 204, ""},
		{"no scope needed", "Bearer good", "", 204, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/v1/x", nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rec := httptest.NewRecorder()
			a.Authed(c.scope, ok).ServeHTTP(rec, req)
			if rec.Code != c.status {
				t.Fatalf("status %d, want %d (%s)", rec.Code, c.status, rec.Body)
			}
			if c.code != "" {
				var body map[string]string
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if body["error"] != c.code {
					t.Fatalf("error %q, want %q", body["error"], c.code)
				}
			}
		})
	}
}
