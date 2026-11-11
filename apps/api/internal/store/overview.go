package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Overview struct {
	OutstandingCents int64
	OpenCount        int
	OverdueCents     int64
	OverdueCount     int
	Paid30dCents     int64
	Paid30dCount     int
	FailedWebhooks   int
}

func (s *Store) Overview(ctx context.Context) (Overview, error) {
	var o Overview
	err := s.pool.QueryRow(ctx, `
		SELECT
			coalesce(sum(total_cents - amount_paid_cents) FILTER (WHERE status = 'open'), 0)::bigint,
			count(*) FILTER (WHERE status = 'open'),
			coalesce(sum(total_cents - amount_paid_cents) FILTER (WHERE status = 'open' AND due_date < `+utcToday+`), 0)::bigint,
			count(*) FILTER (WHERE status = 'open' AND due_date < `+utcToday+`),
			(SELECT coalesce(sum(amount_cents), 0)::bigint FROM payments WHERE method <> 'credit' AND created_at > now() - interval '30 days'),
			(SELECT count(*) FROM payments WHERE method <> 'credit' AND created_at > now() - interval '30 days'),
			(SELECT count(*) FROM webhook_deliveries WHERE status = 'failed')
		FROM invoices`).
		Scan(&o.OutstandingCents, &o.OpenCount, &o.OverdueCents, &o.OverdueCount, &o.Paid30dCents, &o.Paid30dCount, &o.FailedWebhooks)
	return o, err
}

type RecentPayment struct {
	Payment
	InvoiceNumber int
	ClientName    string
}

func (p RecentPayment) InvoiceLabel() string { return invoiceLabel(p.InvoiceNumber) }

func (s *Store) RecentPayments(ctx context.Context, limit int) ([]RecentPayment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, p.invoice_id, p.method::text, p.amount_cents, p.external_ref, p.provider, p.provider_ref, p.note, p.created_at,
		       i.number, c.name
		FROM payments p JOIN invoices i ON i.id = p.invoice_id JOIN clients c ON c.id = i.client_id
		ORDER BY p.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RecentPayment, error) {
		var p RecentPayment
		err := r.Scan(&p.ID, &p.InvoiceID, &p.Method, &p.AmountCents, &p.ExternalRef, &p.Provider, &p.ProviderRef, &p.Note, &p.CreatedAt,
			&p.InvoiceNumber, &p.ClientName)
		return p, err
	})
}
