package store

import (
	"context"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Brand is a business profile an invoice is sent from: the name, contact details and logo
// shown on the invoice and pay page.
type Brand struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Email       *string `json:"email"`
	Phone       *string `json:"phone"`
	Website     *string `json:"website"`
	Address     *string `json:"address"`
	LogoURL     string  `json:"logo_url"`
	LogoDarkURL string  `json:"logo_dark_url"` // optional variant for dark backgrounds
	IsDefault   bool    `json:"is_default"`
	LogoKey     string  `json:"-"`
	LogoDarkKey string  `json:"-"`
	LogoType    string  `json:"-"`
	LogoVersion string  `json:"-"`
}

type BrandInput struct {
	Name    string
	Email   *string
	Phone   *string
	Website *string
	Address *string
}

func (in *BrandInput) validate() error {
	ci := ClientInput{Name: in.Name, Email: in.Email, Phone: in.Phone}
	if err := ci.validate(); err != nil {
		return err
	}
	in.Name, in.Email, in.Phone = ci.Name, ci.Email, ci.Phone
	if in.Website = trimOptional(in.Website); in.Website != nil {
		u, err := url.Parse(*in.Website)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(*in.Website) > 300 {
			return invalid("website", "website must be a full http(s):// address")
		}
	}
	if in.Address = trimOptional(in.Address); in.Address != nil && len(*in.Address) > 500 {
		return invalid("address", "address must be 500 characters or fewer")
	}
	return nil
}

const brandColumns = `b.id, b.name, b.email, b.phone, b.website, b.address,
	coalesce(b.logo_key, ''), coalesce(b.logo_type, ''), coalesce(b.logo_version, ''), b.is_default, coalesce(b.logo_dark_key, '')`

func (s *Store) scanBrand(row interface{ Scan(...any) error }) (Brand, error) {
	var b Brand
	err := row.Scan(&b.ID, &b.Name, &b.Email, &b.Phone, &b.Website, &b.Address, &b.LogoKey, &b.LogoType, &b.LogoVersion, &b.IsDefault, &b.LogoDarkKey)
	s.finishBrand(&b)
	return b, mapErr(err)
}

// finishBrand fills in the logo URL. Logo files are never overwritten (each upload gets a new
// key), so the URL is stable and frozen invoices keep showing the logo they were issued with.
func (s *Store) finishBrand(b *Brand) {
	b.LogoURL, b.LogoDarkURL = "", ""
	base := strings.TrimRight(s.PublicURL, "/") + "/"
	if b.LogoKey != "" {
		b.LogoURL = base + b.LogoKey
	}
	if b.LogoDarkKey != "" {
		b.LogoDarkURL = base + b.LogoDarkKey
	}
}

func (s *Store) ListBrands(ctx context.Context) ([]Brand, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+brandColumns+` FROM brands b ORDER BY b.is_default DESC, b.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Brand, error) { return s.scanBrand(r) })
}

func (s *Store) GetBrand(ctx context.Context, id string) (Brand, error) {
	if !validID(id) {
		return Brand{}, ErrNotFound
	}
	return s.scanBrand(s.pool.QueryRow(ctx, `SELECT `+brandColumns+` FROM brands b WHERE b.id = $1`, id))
}

// EnsureDefaultBrand creates the default profile on first run from the configured business
// name and email, adopting a logo uploaded before profiles existed. It returns the new
// profile's id and whether it already has a logo, or "" if a default already existed.
func (s *Store) EnsureDefaultBrand(ctx context.Context, name, email string) (id string, hasLogo bool, err error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM brands WHERE is_default)`).Scan(&exists); err != nil || exists {
		return "", false, err
	}
	logo, err := s.GetLogo(ctx)
	if err != nil {
		return "", false, err
	}
	var key, typ, ver *string
	if logo != nil {
		key, typ, ver = &logo.StorageKey, &logo.ContentType, &logo.Version
	}
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO brands (name, email, logo_key, logo_type, logo_version, is_default)
		VALUES ($1, $2, $3, $4, $5, true) RETURNING id`, name, nullable(email), key, typ, ver).Scan(&id); err != nil {
		return "", false, err
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM settings WHERE key = 'logo'`)
	return id, logo != nil, err
}

func (s *Store) CreateBrand(ctx context.Context, in BrandInput) (Brand, error) {
	if err := in.validate(); err != nil {
		return Brand{}, err
	}
	b, err := s.scanBrand(s.pool.QueryRow(ctx, `
		INSERT INTO brands AS b (name, email, phone, website, address, is_default)
		VALUES ($1, $2, $3, $4, $5, NOT EXISTS (SELECT 1 FROM brands WHERE is_default))
		RETURNING `+brandColumns, in.Name, in.Email, in.Phone, in.Website, in.Address))
	if err != nil {
		return b, err
	}
	return b, logEvent(ctx, s.pool, logEntry{Action: "brand.created", Summary: "Added business profile " + b.Name})
}

func (s *Store) UpdateBrand(ctx context.Context, id string, in BrandInput) error {
	if err := in.validate(); err != nil {
		return err
	}
	if err := s.execOne(ctx, id, `UPDATE brands SET name = $2, email = $3, phone = $4, website = $5, address = $6 WHERE id = $1`,
		in.Name, in.Email, in.Phone, in.Website, in.Address); err != nil {
		return err
	}
	return logEvent(ctx, s.pool, logEntry{Action: "brand.updated", Summary: "Updated business profile " + in.Name})
}

// SetBrandLogo replaces a brand's logo and returns the previous storage key ("" if none),
// so the caller can delete the old file. An empty key removes the logo.
func (s *Store) SetBrandLogo(ctx context.Context, id, key, contentType, version string) (string, error) {
	if !validID(id) {
		return "", ErrNotFound
	}
	var prev, name string
	err := s.pool.QueryRow(ctx, `
		UPDATE brands b SET logo_key = $2, logo_type = $3, logo_version = $4
		FROM (SELECT logo_key FROM brands WHERE id = $1) old
		WHERE b.id = $1
		RETURNING coalesce(old.logo_key, ''), b.name`, id, nullable(key), nullable(contentType), nullable(version)).Scan(&prev, &name)
	if err = mapErr(err); err != nil {
		return "", err
	}
	summary := "Uploaded a logo for " + name
	if key == "" {
		summary = "Removed the logo for " + name
	}
	return prev, logEvent(ctx, s.pool, logEntry{Action: "brand.logo", Summary: summary})
}

func (s *Store) SetDefaultBrand(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE brands SET is_default = false WHERE is_default AND id <> $1`, id); err != nil {
		return err
	}
	var name string
	if err := tx.QueryRow(ctx, `UPDATE brands SET is_default = true WHERE id = $1 RETURNING name`, id).Scan(&name); err != nil {
		return mapErr(err)
	}
	if err := logEvent(ctx, tx, logEntry{Action: "brand.default", Summary: name + " is now the default business profile"}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteBrand removes a profile. Its invoices and apps fall back to the default profile.
// The default profile can't be deleted. Returns the logo key so its file can be removed.
func (s *Store) DeleteBrand(ctx context.Context, id string) (string, error) {
	if !validID(id) {
		return "", ErrNotFound
	}
	var key, name string
	var isDefault bool
	err := s.pool.QueryRow(ctx, `SELECT coalesce(logo_key, ''), name, is_default FROM brands WHERE id = $1`, id).Scan(&key, &name, &isDefault)
	if err = mapErr(err); err != nil {
		return "", err
	}
	if isDefault {
		return "", &StateError{"the default profile can't be deleted; make another profile the default first"}
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM brands WHERE id = $1`, id); err != nil {
		return "", err
	}
	return key, logEvent(ctx, s.pool, logEntry{Action: "brand.deleted", Summary: "Deleted business profile " + name})
}

// brandFor picks the profile for a new invoice: the one asked for, else the app's, else the default.
func brandFor(ctx context.Context, q querier, appID, requested string) (*string, error) {
	if requested != "" {
		if !validID(requested) {
			return nil, invalid("brand_id", "no business profile with that id")
		}
		var id string
		if err := q.QueryRow(ctx, `SELECT id FROM brands WHERE id = $1`, requested).Scan(&id); err != nil {
			if mapErr(err) == ErrNotFound {
				return nil, invalid("brand_id", "no business profile with that id")
			}
			return nil, err
		}
		return &id, nil
	}
	var id *string
	err := q.QueryRow(ctx, `
		SELECT coalesce((SELECT brand_id FROM apps WHERE id = $1::uuid), (SELECT id FROM brands WHERE is_default))`,
		nullable(appID)).Scan(&id)
	return id, err
}

// senderSnapshot captures a profile's current details for freezing onto an invoice.
func senderSnapshot(ctx context.Context, q querier, brandID *string) ([]byte, error) {
	if brandID == nil {
		return nil, nil
	}
	var snap []byte
	err := q.QueryRow(ctx, `
		SELECT jsonb_build_object('name', name, 'email', email, 'phone', phone, 'website', website,
		                          'address', address, 'logo_key', logo_key, 'logo_dark_key', logo_dark_key)
		FROM brands WHERE id = $1`, *brandID).Scan(&snap)
	return snap, mapErr(err)
}

type senderJSON struct {
	Name        string  `json:"name"`
	Email       *string `json:"email"`
	Phone       *string `json:"phone"`
	Website     *string `json:"website"`
	Address     *string `json:"address"`
	LogoKey     *string `json:"logo_key"`
	LogoDarkKey *string `json:"logo_dark_key"`
}

func sameSender(a, b Brand) bool {
	return a.Name == b.Name && deref(a.Email) == deref(b.Email) && deref(a.Phone) == deref(b.Phone) &&
		deref(a.Website) == deref(b.Website) && deref(a.Address) == deref(b.Address) && a.LogoKey == b.LogoKey && a.LogoDarkKey == b.LogoDarkKey
}

// SetBrandDarkLogo sets (or with an empty key, removes) a profile's dark-mode logo.
func (s *Store) SetBrandDarkLogo(ctx context.Context, id, key, contentType string) error {
	if !validID(id) {
		return ErrNotFound
	}
	var name string
	err := s.pool.QueryRow(ctx, `UPDATE brands SET logo_dark_key = $2, logo_dark_type = $3 WHERE id = $1 RETURNING name`,
		id, nullable(key), nullable(contentType)).Scan(&name)
	if err = mapErr(err); err != nil {
		return err
	}
	summary := "Uploaded a dark-mode logo for " + name
	if key == "" {
		summary = "Removed the dark-mode logo for " + name
	}
	return logEvent(ctx, s.pool, logEntry{Action: "brand.logo", Summary: summary})
}
