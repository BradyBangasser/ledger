package store

import (
	"context"
	"encoding/json"
)

// Logo is the uploaded business logo, kept in the file store.
type Logo struct {
	StorageKey  string `json:"storage_key"`
	ContentType string `json:"content_type"`
	Version     string `json:"version"` // changes on each upload, for cache-busting
}

// GetLogo returns the current logo, or nil if none is set.
func (s *Store) GetLogo(ctx context.Context) (*Logo, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'logo'`).Scan(&raw)
	if err = mapErr(err); err == ErrNotFound {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var l Logo
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// SetLogo stores the logo setting and returns the previous one (so its file can be deleted).
// A nil logo removes it.
func (s *Store) SetLogo(ctx context.Context, l *Logo) (*Logo, error) {
	prev, err := s.GetLogo(ctx)
	if err != nil {
		return nil, err
	}
	if l == nil {
		_, err = s.pool.Exec(ctx, `DELETE FROM settings WHERE key = 'logo'`)
		return prev, err
	}
	raw, _ := json.Marshal(l)
	_, err = s.pool.Exec(ctx, `
		INSERT INTO settings (key, value) VALUES ('logo', $1)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = now()`, raw)
	return prev, err
}
