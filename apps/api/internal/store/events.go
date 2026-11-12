package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Actor is who caused a change. It travels in the request context so every store method can
// record it without extra parameters.
type Actor struct {
	Kind string // admin | app | stripe | client | system
	Name string
}

var (
	ActorAdmin  = Actor{Kind: "admin", Name: "Admin"}
	ActorStripe = Actor{Kind: "stripe", Name: "Stripe"}
	ActorSystem = Actor{Kind: "system", Name: "Ledger"}
)

type actorKey struct{}

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

func actorFrom(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorKey{}).(Actor); ok {
		return a
	}
	return ActorSystem
}

// Event is one entry in the activity log.
type Event struct {
	ID        int64
	At        time.Time
	Actor     Actor
	Action    string
	Summary   string
	InvoiceID string
	ClientID  string
	AppID     string
	Data      json.RawMessage

	// Joined for display.
	InvoiceLabel string
	ClientName   string
	AppName      string
}

// Category groups actions for filtering and icons: invoice, payment, client, app, security, system.
func (e Event) Category() string {
	switch {
	case strings.HasPrefix(e.Action, "payment.") || strings.HasPrefix(e.Action, "credit.") || e.Action == "checkout.started":
		return "payment"
	case strings.HasPrefix(e.Action, "invoice.") || strings.HasPrefix(e.Action, "email."):
		return "invoice"
	case strings.HasPrefix(e.Action, "client.") || strings.HasPrefix(e.Action, "relation.") || strings.HasPrefix(e.Action, "file."):
		return "client"
	case strings.HasPrefix(e.Action, "admin."):
		return "security"
	case strings.HasPrefix(e.Action, "app.") || strings.HasPrefix(e.Action, "key."):
		return "app"
	}
	return "system"
}

type logEntry struct {
	Action    string
	Summary   string
	InvoiceID string
	ClientID  string
	AppID     string
	Data      any
}

// logEvent records an event, inside the caller's transaction when q is one.
func logEvent(ctx context.Context, q querier, e logEntry) error {
	a := actorFrom(ctx)
	var data []byte
	if e.Data != nil {
		var err error
		if data, err = json.Marshal(e.Data); err != nil {
			return err
		}
	}
	_, err := q.Exec(ctx, `
		INSERT INTO events (actor_kind, actor_name, action, summary, invoice_id, client_id, app_id, data)
		VALUES ($1, $2, $3, $4, $5::uuid, $6::uuid, $7::uuid, $8)`,
		a.Kind, a.Name, e.Action, e.Summary, nullable(e.InvoiceID), nullable(e.ClientID), nullable(e.AppID), data)
	return err
}

// Log records an event that isn't tied to a store write (e.g. a sign-in).
func (s *Store) Log(ctx context.Context, action, summary string) error {
	return logEvent(ctx, s.pool, logEntry{Action: action, Summary: summary})
}

// LogInvoiceViewed records that the client opened their invoice, at most once an hour.
func (s *Store) LogInvoiceViewed(ctx context.Context, inv Invoice) error {
	var recent bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM events WHERE invoice_id = $1 AND action = 'invoice.viewed' AND at > now() - interval '1 hour')`,
		inv.ID).Scan(&recent)
	if err != nil || recent {
		return err
	}
	return logEvent(WithActor(ctx, Actor{Kind: "client", Name: inv.Client.Name}), s.pool, logEntry{
		Action: "invoice.viewed", Summary: "Viewed " + inv.Label, InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
	})
}

// LogCheckoutStarted records that the client opened card checkout.
func (s *Store) LogCheckoutStarted(ctx context.Context, inv Invoice, amountCents int64) error {
	return logEvent(WithActor(ctx, Actor{Kind: "client", Name: inv.Client.Name}), s.pool, logEntry{
		Action: "checkout.started", Summary: fmt.Sprintf("Started card checkout for %s", usd(amountCents)),
		InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
	})
}

type EventFilter struct {
	InvoiceID string
	ClientID  string
	AppID     string
	Category  string // invoice | payment | client | app | security | system
	Before    int64  // event id, for paging
	Limit     int
}

var categoryActions = map[string]string{
	"invoice":  `(e.action LIKE 'invoice.%' OR e.action LIKE 'email.%')`,
	"payment":  `(e.action LIKE 'payment.%' OR e.action LIKE 'credit.%' OR e.action = 'checkout.started')`,
	"client":   `(e.action LIKE 'client.%' OR e.action LIKE 'relation.%' OR e.action LIKE 'file.%')`,
	"app":      `(e.action LIKE 'app.%' OR e.action LIKE 'key.%')`,
	"security": `(e.action LIKE 'admin.%')`,
	"system":   `(e.action LIKE 'logo.%' OR e.action LIKE 'brand.%' OR e.action LIKE 'webhook.%')`,
}

// ListEvents returns events newest first, and whether more remain.
func (s *Store) ListEvents(ctx context.Context, f EventFilter) ([]Event, bool, error) {
	var w where
	for _, c := range []struct{ col, v string }{{"e.invoice_id", f.InvoiceID}, {"e.client_id", f.ClientID}, {"e.app_id", f.AppID}} {
		if c.v == "" {
			continue
		}
		if !validID(c.v) {
			return nil, false, nil
		}
		w.add(c.col+" = ?", c.v)
	}
	if f.Category != "" {
		cond, ok := categoryActions[f.Category]
		if !ok {
			return nil, false, invalid("category", "unknown category")
		}
		w.add(cond)
	}
	if f.Before > 0 {
		w.add("e.id < ?", f.Before)
	}
	limit := clampLimit(f.Limit)
	rows, err := s.pool.Query(ctx, `
		SELECT e.id, e.at, e.actor_kind, e.actor_name, e.action, e.summary,
		       coalesce(e.invoice_id::text, ''), coalesce(e.client_id::text, ''), coalesce(e.app_id::text, ''), e.data,
		       coalesce(i.code, ''), coalesce(c.name, ''), coalesce(a.name, '')
		FROM events e
		LEFT JOIN invoices i ON i.id = e.invoice_id
		LEFT JOIN clients c ON c.id = e.client_id
		LEFT JOIN apps a ON a.id = e.app_id`+w.sql()+fmt.Sprintf(` ORDER BY e.id DESC LIMIT %d`, limit+1), w.args...)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var e Event
		err := r.Scan(&e.ID, &e.At, &e.Actor.Kind, &e.Actor.Name, &e.Action, &e.Summary,
			&e.InvoiceID, &e.ClientID, &e.AppID, &e.Data, &e.InvoiceLabel, &e.ClientName, &e.AppName)
		if e.InvoiceLabel != "" {
			e.InvoiceLabel = invoiceLabel(e.InvoiceLabel)
		}
		return e, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}
