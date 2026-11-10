package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

func TestKeyLifecycle(t *testing.T) {
	ctx := context.Background()
	st := store.New(testdb.New(t))

	app, err := st.CreateApp(ctx, store.AppInput{Name: "boozasser"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateApp(ctx, store.AppInput{Name: "boozasser"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate app name: got %v, want ErrConflict", err)
	}

	future := time.Now().Add(time.Hour)
	key, plaintext, err := st.CreateKey(ctx, app.ID, store.KeyInput{Name: "prod", Scopes: []string{"invoices:read"}, ExpiresAt: &future})
	if err != nil {
		t.Fatal(err)
	}

	auth := func() (store.Principal, error) { return st.Authenticate(ctx, plaintext) }
	expect := func(want error) {
		t.Helper()
		if _, err := auth(); !errors.Is(err, want) {
			t.Fatalf("authenticate: got %v, want %v", err, want)
		}
	}

	p, err := auth()
	if err != nil {
		t.Fatal(err)
	}
	if p.AppID != app.ID || !p.Has("invoices:read") || p.Has("invoices:write") {
		t.Fatalf("unexpected principal %+v", p)
	}
	if k, _ := st.GetKey(ctx, app.ID, key.ID); k.LastUsedAt == nil {
		t.Fatal("last_used_at should be recorded")
	}

	if _, err := st.Authenticate(ctx, "ldg_nope"); !errors.Is(err, store.ErrKeyInvalid) {
		t.Fatalf("unknown key: got %v", err)
	}

	// Expire, then renew with different scopes.
	past := time.Now().Add(-time.Second)
	if err := st.UpdateKey(ctx, app.ID, key.ID, store.KeyInput{Name: "prod", Scopes: []string{"invoices:read"}, ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	expect(store.ErrKeyExpired)
	if err := st.UpdateKey(ctx, app.ID, key.ID, store.KeyInput{Name: "prod", Scopes: []string{"invoices:write"}}); err != nil {
		t.Fatal(err)
	}
	if p, err := auth(); err != nil || p.Has("invoices:read") || !p.Has("invoices:write") || p.ExpiresAt != nil {
		t.Fatalf("after renew: %+v, %v", p, err)
	}

	// Disabling the app blocks its keys; re-enabling restores them.
	if err := st.SetAppDisabled(ctx, app.ID, true); err != nil {
		t.Fatal(err)
	}
	expect(store.ErrAppDisabled)
	if err := st.SetAppDisabled(ctx, app.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := auth(); err != nil {
		t.Fatal(err)
	}

	if err := st.RevokeKey(ctx, app.ID, key.ID); err != nil {
		t.Fatal(err)
	}
	expect(store.ErrKeyRevoked)

	// Keys are scoped to their app.
	other, _ := st.CreateApp(ctx, store.AppInput{Name: "other"})
	if _, err := st.GetKey(ctx, other.ID, key.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-app key lookup: got %v", err)
	}
	if err := st.RevokeKey(ctx, other.ID, key.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-app revoke: got %v", err)
	}
	if _, err := st.GetApp(ctx, "not-a-uuid"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("malformed id: got %v", err)
	}
}

func TestKeyStatus(t *testing.T) {
	now := time.Now()
	soon, later, past := now.Add(time.Hour), now.Add(30*24*time.Hour), now.Add(-time.Hour)
	cases := []struct {
		k      store.APIKey
		status store.KeyStatus
		soon   bool
	}{
		{store.APIKey{}, store.KeyActive, false},
		{store.APIKey{ExpiresAt: &later}, store.KeyActive, false},
		{store.APIKey{ExpiresAt: &soon}, store.KeyActive, true},
		{store.APIKey{ExpiresAt: &past}, store.KeyExpired, false},
		{store.APIKey{ExpiresAt: &later, RevokedAt: &past}, store.KeyRevoked, false},
	}
	for i, c := range cases {
		if got := c.k.Status(now); got != c.status {
			t.Errorf("case %d: status %s, want %s", i, got, c.status)
		}
		if got := c.k.ExpiringSoon(now); got != c.soon {
			t.Errorf("case %d: expiring soon %v, want %v", i, got, c.soon)
		}
	}
}
