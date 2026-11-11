package store

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

type Client struct {
	ID          string  `json:"id"`
	AppID       string  `json:"-"` // empty for direct clients
	AppName     string  `json:"-"`
	ExternalRef string  `json:"external_ref"`
	Name        string  `json:"name"`
	Email       *string `json:"email"`
	// What the client still owes across open invoices.
	BalanceCents int64     `json:"balance_cents"`
	CreatedAt    time.Time `json:"created_at"`
}

type ClientInput struct {
	Name  string
	Email *string
}

func (in *ClientInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return invalid("name", "name is required")
	}
	if len(in.Name) > 200 {
		return invalid("name", "name must be 200 characters or fewer")
	}
	if in.Email != nil {
		e := strings.TrimSpace(*in.Email)
		if e == "" {
			in.Email = nil
		} else if a, err := mail.ParseAddress(e); err != nil || a.Address != e || len(e) > 254 {
			return invalid("email", "email %q is not a valid address", e)
		} else {
			in.Email = &e
		}
	}
	return nil
}

func validateRef(field, ref string) error {
	if ref == "" {
		return invalid(field, "%s is required", field)
	}
	if len(ref) > 200 {
		return invalid(field, "%s must be 200 characters or fewer", field)
	}
	return nil
}

const clientSelect = `
	SELECT c.id, coalesce(c.app_id::text, ''), coalesce(a.name, ''), c.external_ref, c.name, c.email,
	       coalesce((SELECT sum(i.total_cents - i.amount_paid_cents) FROM invoices i
	                 WHERE i.client_id = c.id AND i.status = 'open'), 0)::bigint,
	       c.created_at
	FROM clients c LEFT JOIN apps a ON a.id = c.app_id`

func scanClient(row interface{ Scan(...any) error }) (Client, error) {
	var c Client
	err := row.Scan(&c.ID, &c.AppID, &c.AppName, &c.ExternalRef, &c.Name, &c.Email, &c.BalanceCents, &c.CreatedAt)
	return c, mapErr(err)
}

// UpsertClient creates the app's client with this ref, or updates its name and email.
func (s *Store) UpsertClient(ctx context.Context, appID, ref string, in ClientInput) (Client, bool, error) {
	if !validID(appID) {
		return Client{}, false, ErrNotFound
	}
	if err := validateRef("external_ref", ref); err != nil {
		return Client{}, false, err
	}
	if err := in.validate(); err != nil {
		return Client{}, false, err
	}
	var (
		id      string
		created bool
	)
	err := s.pool.QueryRow(ctx, `
		INSERT INTO clients (app_id, external_ref, name, email) VALUES ($1, $2, $3, $4)
		ON CONFLICT (app_id, external_ref) DO UPDATE SET name = excluded.name, email = excluded.email
		RETURNING id, xmax = 0`, appID, ref, in.Name, in.Email).Scan(&id, &created)
	if err != nil {
		return Client{}, false, mapErr(err)
	}
	c, err := s.GetClient(ctx, appID, id)
	return c, created, err
}

// GetClient looks a client up by id. An empty appID matches any app (admin use only).
func (s *Store) GetClient(ctx context.Context, appID, id string) (Client, error) {
	if !validID(id) || (appID != "" && !validID(appID)) {
		return Client{}, ErrNotFound
	}
	return scanClient(s.pool.QueryRow(ctx, clientSelect+` WHERE c.id = $1 AND ($2 = '' OR c.app_id::text = $2)`, id, appID))
}

func (s *Store) GetClientByRef(ctx context.Context, appID, ref string) (Client, error) {
	if !validID(appID) {
		return Client{}, ErrNotFound
	}
	return scanClient(s.pool.QueryRow(ctx, clientSelect+` WHERE c.app_id = $1 AND c.external_ref = $2`, appID, ref))
}

// UpdateClient changes a client's name and email by id (admin use).
func (s *Store) UpdateClient(ctx context.Context, id string, in ClientInput) error {
	if err := in.validate(); err != nil {
		return err
	}
	return s.execOne(ctx, id, `UPDATE clients SET name = $2, email = $3 WHERE id = $1`, in.Name, in.Email)
}

type ClientFilter struct {
	AppID         string // empty = all (admin only); DirectApp = clients with no app
	Query         string // matches name, email or external ref
	StartingAfter string // client id from the previous page
	Limit         int
}

// ListClients returns newest clients first, and whether more remain.
func (s *Store) ListClients(ctx context.Context, f ClientFilter) ([]Client, bool, error) {
	var w where
	switch {
	case f.AppID == DirectApp:
		w.add("c.app_id IS NULL")
	case f.AppID != "":
		if !validID(f.AppID) {
			return nil, false, nil
		}
		w.add("c.app_id = ?", f.AppID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		w.add("(c.name ILIKE ? OR c.email ILIKE ? OR c.external_ref ILIKE ?)", like(q), like(q), like(q))
	}
	if f.StartingAfter != "" {
		if !validID(f.StartingAfter) {
			return nil, false, invalid("starting_after", "starting_after is not a valid id")
		}
		w.add("(c.created_at, c.id) < (SELECT created_at, id FROM clients WHERE id = ?)", f.StartingAfter)
	}
	limit := clampLimit(f.Limit)
	rows, err := s.pool.Query(ctx, clientSelect+w.sql()+fmt.Sprintf(" ORDER BY c.created_at DESC, c.id DESC LIMIT %d", limit+1), w.args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// where builds a WHERE clause, numbering ? placeholders as $1, $2, ...
type where struct {
	conds []string
	args  []any
}

func (w *where) add(cond string, args ...any) {
	for _, a := range args {
		w.args = append(w.args, a)
		cond = strings.Replace(cond, "?", fmt.Sprintf("$%d", len(w.args)), 1)
	}
	w.conds = append(w.conds, cond)
}

func (w *where) sql() string {
	if len(w.conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w.conds, " AND ")
}

func like(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// AllClients returns every client ordered by app then name, for admin pickers.
func (s *Store) AllClients(ctx context.Context) ([]Client, error) {
	rows, err := s.pool.Query(ctx, clientSelect+` ORDER BY a.name NULLS FIRST, c.name, c.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DirectApp is the filter value for clients and invoices that belong to no app.
const DirectApp = "direct"

// FindOrCreateDirectClient returns the direct client with this email, creating one if needed.
// Without an email, a new client is always created.
func (s *Store) FindOrCreateDirectClient(ctx context.Context, in ClientInput) (Client, error) {
	if err := in.validate(); err != nil {
		return Client{}, err
	}
	ref := "direct-" + randomToken(6)
	var id string
	var err error
	if in.Email != nil {
		err = s.pool.QueryRow(ctx, `
			INSERT INTO clients (external_ref, name, email) VALUES ($1, $2, $3)
			ON CONFLICT (lower(email)) WHERE app_id IS NULL AND email IS NOT NULL
			DO UPDATE SET email = clients.email
			RETURNING id`, ref, in.Name, in.Email).Scan(&id)
	} else {
		err = s.pool.QueryRow(ctx, `INSERT INTO clients (external_ref, name) VALUES ($1, $2) RETURNING id`, ref, in.Name).Scan(&id)
	}
	if err != nil {
		return Client{}, mapErr(err)
	}
	return s.GetClient(ctx, "", id)
}
