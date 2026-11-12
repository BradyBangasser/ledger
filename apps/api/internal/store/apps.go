package store

import (
	"context"
	"errors"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/apikey"
)

type App struct {
	BrandID       string // default business profile for this app's invoices; "" = the default profile
	ID            string
	Name          string
	WebhookURL    *string
	WebhookSecret string
	DisabledAt    *time.Time
	CreatedAt     time.Time
}

type AppSummary struct {
	ID         string
	Name       string
	WebhookURL *string
	DisabledAt *time.Time
	CreatedAt  time.Time
	ActiveKeys int
	TotalKeys  int
	BrandName  string // the app's business profile; "" means the default profile
}

type AppInput struct {
	Name       string
	WebhookURL *string
	BrandID    string // "" = use the default profile
}

func (s *Store) ListApps(ctx context.Context) ([]AppSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.name, a.webhook_url, a.disabled_at, a.created_at,
		       count(k.id) FILTER (WHERE k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())),
		       count(k.id), coalesce(b.name, '')
		FROM apps a
		LEFT JOIN api_keys k ON k.app_id = a.id
		LEFT JOIN brands b ON b.id = a.brand_id
		GROUP BY a.id, b.name
		ORDER BY a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppSummary
	for rows.Next() {
		var a AppSummary
		if err := rows.Scan(&a.ID, &a.Name, &a.WebhookURL, &a.DisabledAt, &a.CreatedAt, &a.ActiveKeys, &a.TotalKeys, &a.BrandName); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetApp(ctx context.Context, id string) (App, error) {
	var a App
	if !validID(id) {
		return a, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, webhook_url, webhook_secret, disabled_at, created_at, coalesce(brand_id::text, '')
		FROM apps WHERE id = $1`, id).
		Scan(&a.ID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &a.DisabledAt, &a.CreatedAt, &a.BrandID)
	return a, mapErr(err)
}

func (s *Store) CreateApp(ctx context.Context, in AppInput) (App, error) {
	var a App
	if in.BrandID != "" && !validID(in.BrandID) {
		return a, invalid("brand_id", "no business profile with that id")
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO apps (name, webhook_url, webhook_secret, brand_id) VALUES ($1, $2, $3, $4::uuid)
		RETURNING id, name, webhook_url, webhook_secret, disabled_at, created_at, coalesce(brand_id::text, '')`,
		in.Name, in.WebhookURL, apikey.GenerateWebhookSecret(), nullable(in.BrandID)).
		Scan(&a.ID, &a.Name, &a.WebhookURL, &a.WebhookSecret, &a.DisabledAt, &a.CreatedAt, &a.BrandID)
	if isFKViolation(err) {
		return a, invalid("brand_id", "no business profile with that id")
	}
	if err = mapErr(err); err != nil {
		return a, err
	}
	return a, logEvent(ctx, s.pool, logEntry{Action: "app.created", Summary: "Created app " + a.Name, AppID: a.ID})
}

func (s *Store) UpdateApp(ctx context.Context, id string, in AppInput) error {
	if in.BrandID != "" && !validID(in.BrandID) {
		return invalid("brand_id", "no business profile with that id")
	}
	err := s.execOne(ctx, id, `UPDATE apps SET name = $2, webhook_url = $3, brand_id = $4::uuid WHERE id = $1`, in.Name, in.WebhookURL, nullable(in.BrandID))
	if errors.Is(err, ErrNotFound) || isFKViolation(err) {
		if isFKViolation(err) {
			return invalid("brand_id", "no business profile with that id")
		}
		return err
	}
	if err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "app.updated", Summary: "Updated settings for " + in.Name, AppID: id})
}

// SetAppDisabled turns all of an app's keys off (or back on) without touching the keys themselves.
func (s *Store) SetAppDisabled(ctx context.Context, id string, disabled bool) error {
	if err := s.execOne(ctx, id, `
		UPDATE apps SET disabled_at = CASE WHEN $2 THEN coalesce(disabled_at, now()) ELSE NULL END
		WHERE id = $1`, disabled); err != nil {
		return err
	}
	action, summary := "app.enabled", "Enabled the app"
	if disabled {
		action, summary = "app.disabled", "Disabled the app; all of its keys are rejected"
	}
	return logEvent(ctx, s.pool, logEntry{Action: action, Summary: summary, AppID: id})
}

func (s *Store) RotateWebhookSecret(ctx context.Context, id string) error {
	if err := s.execOne(ctx, id, `UPDATE apps SET webhook_secret = $2 WHERE id = $1`, apikey.GenerateWebhookSecret()); err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "app.secret_rotated", Summary: "Rotated the webhook signing secret", AppID: id})
}

// execOne runs an update keyed by id and reports ErrNotFound when no row matched.
func (s *Store) execOne(ctx context.Context, id, query string, args ...any) error {
	if !validID(id) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, query, append([]any{id}, args...)...)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
