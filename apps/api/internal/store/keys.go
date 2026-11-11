package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/apikey"
)

type APIKey struct {
	ID         string
	AppID      string
	Name       string
	Prefix     string
	Scopes     []string
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
}

type KeyStatus string

const (
	KeyActive  KeyStatus = "active"
	KeyExpired KeyStatus = "expired"
	KeyRevoked KeyStatus = "revoked"
)

func (k APIKey) Status(now time.Time) KeyStatus {
	switch {
	case k.RevokedAt != nil:
		return KeyRevoked
	case k.ExpiresAt != nil && !now.Before(*k.ExpiresAt):
		return KeyExpired
	default:
		return KeyActive
	}
}

// ExpiringSoon is true for an active key that expires within a week.
func (k APIKey) ExpiringSoon(now time.Time) bool {
	return k.Status(now) == KeyActive && k.ExpiresAt != nil && k.ExpiresAt.Sub(now) < 7*24*time.Hour
}

type KeyInput struct {
	Name      string
	Scopes    []string // must already be normalized with apikey.Normalize
	ExpiresAt *time.Time
}

const keyColumns = `id, app_id, name, prefix, scopes, expires_at, revoked_at, last_used_at, created_at`

func scanKey(row interface{ Scan(...any) error }) (APIKey, error) {
	var k APIKey
	err := row.Scan(&k.ID, &k.AppID, &k.Name, &k.Prefix, &k.Scopes, &k.ExpiresAt, &k.RevokedAt, &k.LastUsedAt, &k.CreatedAt)
	return k, mapErr(err)
}

// ListKeys returns an app's keys, live ones first, newest first.
func (s *Store) ListKeys(ctx context.Context, appID string) ([]APIKey, error) {
	if !validID(appID) {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+keyColumns+` FROM api_keys WHERE app_id = $1
		ORDER BY (revoked_at IS NOT NULL OR (expires_at IS NOT NULL AND expires_at <= now())), created_at DESC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) GetKey(ctx context.Context, appID, keyID string) (APIKey, error) {
	if !validID(appID) || !validID(keyID) {
		return APIKey{}, ErrNotFound
	}
	return scanKey(s.pool.QueryRow(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE app_id = $1 AND id = $2`, appID, keyID))
}

// CreateKey stores a new key and returns it with its plaintext, which is never retrievable again.
func (s *Store) CreateKey(ctx context.Context, appID string, in KeyInput) (APIKey, string, error) {
	if !validID(appID) {
		return APIKey{}, "", ErrNotFound
	}
	plaintext, prefix := apikey.Generate()
	k, err := scanKey(s.pool.QueryRow(ctx, `
		INSERT INTO api_keys (app_id, name, prefix, key_hash, scopes, expires_at)
		SELECT id, $2, $3, $4, $5, $6 FROM apps WHERE id = $1
		RETURNING `+keyColumns,
		appID, in.Name, prefix, apikey.Hash(plaintext), in.Scopes, in.ExpiresAt))
	if err != nil {
		return APIKey{}, "", err
	}
	return k, plaintext, logEvent(ctx, s.pool, logEntry{Action: "key.created",
		Summary: fmt.Sprintf("Created API key %q (%s)", k.Name, strings.Join(k.Scopes, ", ")), AppID: appID})
}

// UpdateKey changes a key's name, scopes and expiry. Revoked keys stay revoked.
func (s *Store) UpdateKey(ctx context.Context, appID, keyID string, in KeyInput) error {
	if !validID(appID) {
		return ErrNotFound
	}
	if err := s.execOne(ctx, keyID, `
		UPDATE api_keys SET name = $3, scopes = $4, expires_at = $5
		WHERE id = $1 AND app_id = $2`, appID, in.Name, in.Scopes, in.ExpiresAt); err != nil {
		return err
	}
	expiry := "never expires"
	if in.ExpiresAt != nil {
		expiry = "expires " + in.ExpiresAt.UTC().Format("Jan 2, 2006")
	}
	return logEvent(ctx, s.pool, logEntry{Action: "key.updated",
		Summary: fmt.Sprintf("Updated API key %q: %s; %s", in.Name, strings.Join(in.Scopes, ", "), expiry), AppID: appID})
}

func (s *Store) RevokeKey(ctx context.Context, appID, keyID string) error {
	if !validID(appID) {
		return ErrNotFound
	}
	if err := s.execOne(ctx, keyID, `
		UPDATE api_keys SET revoked_at = coalesce(revoked_at, now())
		WHERE id = $1 AND app_id = $2`, appID); err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "key.revoked", Summary: "Revoked an API key", AppID: appID})
}

// Principal is the identity behind an authenticated API request.
type Principal struct {
	KeyID     string
	KeyName   string
	AppID     string
	AppName   string
	Scopes    []string
	ExpiresAt *time.Time
}

func (p Principal) Has(scope string) bool { return slices.Contains(p.Scopes, scope) }

// Authenticate resolves a plaintext key to its app, rejecting unknown, revoked and expired keys
// and keys whose app is disabled.
func (s *Store) Authenticate(ctx context.Context, plaintext string) (Principal, error) {
	var (
		p          Principal
		revokedAt  *time.Time
		disabledAt *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT k.id, k.name, a.id, a.name, k.scopes, k.expires_at, k.revoked_at, a.disabled_at
		FROM api_keys k JOIN apps a ON a.id = k.app_id
		WHERE k.key_hash = $1`, apikey.Hash(plaintext)).
		Scan(&p.KeyID, &p.KeyName, &p.AppID, &p.AppName, &p.Scopes, &p.ExpiresAt, &revokedAt, &disabledAt)
	if err = mapErr(err); err != nil {
		if err == ErrNotFound {
			return Principal{}, ErrKeyInvalid
		}
		return Principal{}, err
	}

	switch {
	case revokedAt != nil:
		return Principal{}, ErrKeyRevoked
	case p.ExpiresAt != nil && !s.now().Before(*p.ExpiresAt):
		return Principal{}, ErrKeyExpired
	case disabledAt != nil:
		return Principal{}, ErrAppDisabled
	}

	// Record usage at most once a minute per key to avoid a write on every request.
	if _, err := s.pool.Exec(ctx, `
		UPDATE api_keys SET last_used_at = now()
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, p.KeyID); err != nil {
		slog.Warn("record key usage", "key", p.KeyID, "err", err)
	}
	return p, nil
}
