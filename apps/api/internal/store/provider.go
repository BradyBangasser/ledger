package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// GetInvoiceByToken finds an invoice by its public pay token.
func (s *Store) GetInvoiceByToken(ctx context.Context, token string) (Invoice, error) {
	if token == "" || len(token) > 100 {
		return Invoice{}, ErrNotFound
	}
	var id string
	if err := s.pool.QueryRow(ctx, `SELECT id FROM invoices WHERE pay_token = $1`, token).Scan(&id); err != nil {
		return Invoice{}, mapErr(err)
	}
	return s.GetInvoice(ctx, "", id)
}

// ProviderPayment is money a processor reports as collected for an invoice.
type ProviderPayment struct {
	InvoiceID   string
	Method      string // "card"
	AmountCents int64
	Provider    string // "stripe"
	ProviderRef string // payment intent id; dedupes replays
}

// ApplyProviderEvent stores an inbound processor event and, if pay is set, records the payment,
// all in one transaction. An event id seen before is a no-op (duplicate is true).
//
// Unlike manual payments, processor payments are never rejected: the money has already moved.
// A payment on a void or already-paid invoice is recorded and shows up as a refund due.
func (s *Store) ApplyProviderEvent(ctx context.Context, provider, eventID, eventType string, payload []byte, pay *ProviderPayment) (duplicate bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO provider_events (provider, event_id, type, payload) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, provider, eventID, eventType, payload)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return true, nil
	}

	if pay != nil {
		if err := s.recordProviderPayment(ctx, tx, *pay); err != nil {
			return false, err
		}
	}
	return false, tx.Commit(ctx)
}

func (s *Store) recordProviderPayment(ctx context.Context, tx pgx.Tx, pay ProviderPayment) error {
	if !validID(pay.InvoiceID) {
		slog.Warn("provider payment for unknown invoice", "provider", pay.Provider, "ref", pay.ProviderRef, "invoice", pay.InvoiceID)
		return nil
	}
	var owner string
	var status InvoiceStatus
	err := tx.QueryRow(ctx, `SELECT coalesce(app_id::text, ''), status::text FROM invoices WHERE id = $1 FOR UPDATE`, pay.InvoiceID).Scan(&owner, &status)
	if err = mapErr(err); err == ErrNotFound {
		slog.Warn("provider payment for unknown invoice", "provider", pay.Provider, "ref", pay.ProviderRef, "invoice", pay.InvoiceID)
		return nil
	} else if err != nil {
		return err
	}

	p, err := scanPayment(tx.QueryRow(ctx, `
		INSERT INTO payments (invoice_id, method, amount_cents, provider, provider_ref)
		VALUES ($1, $2::payment_method, $3, $4, $5)
		ON CONFLICT (provider, provider_ref) WHERE provider_ref IS NOT NULL DO NOTHING
		RETURNING `+paymentColumns, pay.InvoiceID, pay.Method, pay.AmountCents, pay.Provider, pay.ProviderRef))
	if err == ErrNotFound {
		return nil // this payment was already recorded via another event
	}
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE invoices SET
			amount_paid_cents = amount_paid_cents + $2,
			status  = CASE WHEN status = 'open' AND amount_paid_cents + $2 >= total_cents THEN 'paid'::invoice_status ELSE status END,
			paid_at = CASE WHEN status = 'open' AND amount_paid_cents + $2 >= total_cents THEN now() ELSE paid_at END
		WHERE id = $1`, pay.InvoiceID, pay.AmountCents); err != nil {
		return err
	}

	inv, err := s.getInvoice(ctx, tx, "", pay.InvoiceID)
	if err != nil {
		return err
	}
	if refund := inv.RefundDueCents(); refund > 0 {
		slog.Warn("payment received that isn't owed; refund due", "invoice", inv.Label, "refund_cents", refund, "ref", pay.ProviderRef)
	}
	if err := enqueue(ctx, tx, owner, "payment.created", map[string]any{"payment": p, "invoice": inv}); err != nil {
		return err
	}
	if err := logPayment(ctx, tx, inv, p); err != nil {
		return err
	}
	if refund := inv.RefundDueCents(); refund > 0 {
		if err := logEvent(ctx, tx, logEntry{Action: "payment.refund_due", Summary: fmt.Sprintf("Refund due: %s arrived after %s was %s", usd(refund), inv.Label, inv.Status),
			InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID}); err != nil {
			return err
		}
	}
	if status == InvoiceOpen && inv.Status == InvoicePaid {
		if err := enqueue(ctx, tx, owner, "invoice.paid", map[string]any{"invoice": inv}); err != nil {
			return err
		}
		return logPaid(ctx, tx, inv)
	}
	return nil
}
