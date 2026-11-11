package store

import (
	"context"
	"encoding/json"
)

// Logo is the single logo uploaded before business profiles existed. EnsureDefaultBrand moves
// it onto the default profile.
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
