package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// InvoiceEmail is an invoice email sent by ledger, with open and click tracking.
type InvoiceEmail struct {
	ID             string
	InvoiceID      string
	To             string
	Subject        string
	CreatedAt      time.Time
	SentAt         *time.Time
	Error          *string
	OpenCount      int
	FirstOpenedAt  *time.Time
	LastOpenedAt   *time.Time
	ClickCount     int
	FirstClickedAt *time.Time
}

const emailColumns = `id, invoice_id, to_address, subject, created_at, sent_at, error,
	open_count, first_opened_at, last_opened_at, click_count, first_clicked_at`

func scanEmail(row interface{ Scan(...any) error }) (InvoiceEmail, error) {
	var e InvoiceEmail
	err := row.Scan(&e.ID, &e.InvoiceID, &e.To, &e.Subject, &e.CreatedAt, &e.SentAt, &e.Error,
		&e.OpenCount, &e.FirstOpenedAt, &e.LastOpenedAt, &e.ClickCount, &e.FirstClickedAt)
	return e, mapErr(err)
}

// CreateInvoiceEmail records an email about to be sent, so its id can go in tracking links.
func (s *Store) CreateInvoiceEmail(ctx context.Context, invoiceID, to, subject string) (InvoiceEmail, error) {
	if !validID(invoiceID) {
		return InvoiceEmail{}, ErrNotFound
	}
	return scanEmail(s.pool.QueryRow(ctx, `
		INSERT INTO invoice_emails (invoice_id, to_address, subject) VALUES ($1, $2, $3)
		RETURNING `+emailColumns, invoiceID, to, subject))
}

// FinishInvoiceEmail records whether sending worked, and logs it.
func (s *Store) FinishInvoiceEmail(ctx context.Context, inv Invoice, emailID string, sendErr error) error {
	e := logEntry{InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID, Data: map[string]any{"email_id": emailID}}
	var to string
	if sendErr != nil {
		msg := sendErr.Error()
		if err := s.pool.QueryRow(ctx, `UPDATE invoice_emails SET error = $2 WHERE id = $1 RETURNING to_address`, emailID, msg).Scan(&to); err != nil {
			return err
		}
		e.Action, e.Summary = "email.failed", fmt.Sprintf("Couldn't email %s to %s: %s", inv.Label, to, msg)
	} else {
		if err := s.pool.QueryRow(ctx, `UPDATE invoice_emails SET sent_at = now(), error = NULL WHERE id = $1 RETURNING to_address`, emailID).Scan(&to); err != nil {
			return err
		}
		e.Action, e.Summary = "email.sent", fmt.Sprintf("Emailed %s to %s", inv.Label, to)
	}
	return logEvent(ctx, s.pool, e)
}

func (s *Store) ListInvoiceEmails(ctx context.Context, invoiceID string) ([]InvoiceEmail, error) {
	if !validID(invoiceID) {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT `+emailColumns+` FROM invoice_emails WHERE invoice_id = $1 ORDER BY created_at DESC`, invoiceID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (InvoiceEmail, error) { return scanEmail(r) })
}

// RecordEmailOpen counts an open (the tracking image loaded). Only the first is logged.
// Mail apps that preload images (e.g. Apple Mail Privacy Protection) can report opens early.
func (s *Store) RecordEmailOpen(ctx context.Context, emailID string) error {
	if !validID(emailID) {
		return ErrNotFound
	}
	var first bool
	var invoiceID, to string
	err := s.pool.QueryRow(ctx, `
		UPDATE invoice_emails SET open_count = open_count + 1, last_opened_at = now(),
		       first_opened_at = coalesce(first_opened_at, now())
		WHERE id = $1 AND sent_at IS NOT NULL
		RETURNING open_count = 1, invoice_id, to_address`, emailID).Scan(&first, &invoiceID, &to)
	if err = mapErr(err); err != nil || !first {
		return err
	}
	return s.logEmailEvent(ctx, invoiceID, emailID, "email.opened", "Opened the invoice email sent to "+to)
}

// RecordEmailClick counts a visit to the pay page from an email's link. Only the first is logged.
func (s *Store) RecordEmailClick(ctx context.Context, emailID, invoiceID string) error {
	if !validID(emailID) || !validID(invoiceID) {
		return ErrNotFound
	}
	var first bool
	var to string
	err := s.pool.QueryRow(ctx, `
		UPDATE invoice_emails SET click_count = click_count + 1, first_clicked_at = coalesce(first_clicked_at, now())
		WHERE id = $1 AND invoice_id = $2
		RETURNING click_count = 1, to_address`, emailID, invoiceID).Scan(&first, &to)
	if err = mapErr(err); err != nil || !first {
		return err
	}
	return s.logEmailEvent(ctx, invoiceID, emailID, "email.clicked", "Opened the invoice from the email sent to "+to)
}

func (s *Store) logEmailEvent(ctx context.Context, invoiceID, emailID, action, summary string) error {
	inv, err := s.GetInvoice(ctx, "", invoiceID)
	if err != nil {
		return err
	}
	return logEvent(WithActor(ctx, Actor{Kind: "client", Name: inv.Client.Name}), s.pool, logEntry{
		Action: action, Summary: summary, InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
		Data: map[string]any{"email_id": emailID},
	})
}

// InvoiceViews returns how many times the client opened the invoice page (at most one per
// hour is counted) and when they last did.
func (s *Store) InvoiceViews(ctx context.Context, invoiceID string) (int, *time.Time, error) {
	var n int
	var last *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT count(*), max(at) FROM events WHERE invoice_id = $1 AND action = 'invoice.viewed'`, invoiceID).Scan(&n, &last)
	return n, last, err
}
