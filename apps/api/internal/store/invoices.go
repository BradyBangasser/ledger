package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bbangasser/ledger/apps/api/internal/money"
)

type InvoiceStatus string

const (
	InvoiceOpen InvoiceStatus = "open"
	InvoicePaid InvoiceStatus = "paid"
	InvoiceVoid InvoiceStatus = "void"
)

type Invoice struct {
	ID       string        `json:"id"`
	Number   int           `json:"number"` // internal sequence; show Label to people
	Code     string        `json:"code"`   // random, e.g. 7KQ49XWM2HD4
	Label    string        `json:"label"`  // INV-7KQ4-9XWM-2HD4
	Revision int           `json:"revision"`
	AppID    string        `json:"-"` // empty for direct invoices
	AppName  string        `json:"-"`
	Client   InvoiceClient `json:"client"`
	// Brand is who the invoice is from, as frozen when it was issued (or last refreshed).
	Brand           Brand         `json:"brand"`
	ExternalRef     *string       `json:"external_ref"`
	Status          InvoiceStatus `json:"status"`
	Currency        string        `json:"currency"`
	TotalCents      int64         `json:"total_cents"`
	AmountPaidCents int64         `json:"amount_paid_cents"`
	AmountDueCents  int64         `json:"amount_due_cents"`
	Memo            *string       `json:"memo"`
	DueDate         *string       `json:"due_date"` // YYYY-MM-DD
	PayToken        string        `json:"-"`
	CreatedAt       time.Time     `json:"created_at"`
	PaidAt          *time.Time    `json:"paid_at"`
	VoidedAt        *time.Time    `json:"voided_at"`
	PayURL          string        `json:"pay_url"`
	Lines           []Line        `json:"lines,omitempty"`
	Payments        []Payment     `json:"payments,omitempty"`
}

// RefundDueCents is money received that isn't owed: any payment on a void invoice, or the
// excess on an overpaid one. This only happens when a card payment lands after the invoice
// was voided or paid another way.
func (i Invoice) RefundDueCents() int64 {
	if i.Status == InvoiceVoid {
		return i.AmountPaidCents
	}
	return max(0, i.AmountPaidCents-i.TotalCents)
}

// PaidCents is money actually received (excluding credits).
func (i Invoice) PaidCents() int64 {
	var n int64
	for _, p := range i.Payments {
		if p.Method != "credit" {
			n += p.AmountCents
		}
	}
	return n
}

// CreditCents is the amount settled by credits rather than payments.
func (i Invoice) CreditCents() int64 {
	var n int64
	for _, p := range i.Payments {
		if p.Method == "credit" {
			n += p.AmountCents
		}
	}
	return n
}

// Overdue is true for an open invoice whose due date has passed.
func (i Invoice) Overdue(now time.Time) bool {
	return i.Status == InvoiceOpen && i.DueDate != nil && *i.DueDate < now.UTC().Format("2006-01-02")
}

type InvoiceClient struct {
	ID          string  `json:"id"`
	ExternalRef string  `json:"external_ref"`
	Name        string  `json:"name"`
	Email       *string `json:"email"`
}

type Line struct {
	Description     string `json:"description"`
	Quantity        int64  `json:"quantity"`
	UnitAmountCents int64  `json:"unit_amount_cents"`
	AmountCents     int64  `json:"amount_cents"`
}

type Payment struct {
	ID          string    `json:"id"`
	InvoiceID   string    `json:"invoice_id"`
	Method      string    `json:"method"`
	AmountCents int64     `json:"amount_cents"`
	ExternalRef *string   `json:"external_ref"`
	Provider    *string   `json:"provider"`     // e.g. "stripe" for card payments
	ProviderRef *string   `json:"provider_ref"` // e.g. the Stripe payment intent id
	Note        *string   `json:"note"`
	CreatedAt   time.Time `json:"created_at"`
}

// querier is satisfied by both the pool and a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const invoiceSelect = `
	SELECT i.id, i.number, coalesce(i.app_id::text, ''), coalesce(a.name, ''), c.id, c.external_ref, c.name, c.email,
	       i.external_ref, i.status::text, i.currency, i.total_cents, i.amount_paid_cents,
	       i.memo, i.due_date::text, i.pay_token, i.created_at, i.paid_at, i.voided_at, i.code, i.revision,
	       coalesce(b.id::text, ''), coalesce(b.name, ''), b.email, b.phone, b.website, b.address,
	       coalesce(b.logo_key, ''), coalesce(b.logo_type, ''), coalesce(b.logo_version, ''), coalesce(b.is_default, false),
	       coalesce(b.logo_dark_key, ''), i.sender
	FROM invoices i
	JOIN clients c ON c.id = i.client_id
	LEFT JOIN apps a ON a.id = i.app_id
	LEFT JOIN brands b ON b.id = coalesce(i.brand_id, (SELECT id FROM brands WHERE is_default))`

func (s *Store) scanInvoice(row interface{ Scan(...any) error }) (Invoice, error) {
	var i Invoice
	var sender []byte
	err := row.Scan(&i.ID, &i.Number, &i.AppID, &i.AppName, &i.Client.ID, &i.Client.ExternalRef, &i.Client.Name, &i.Client.Email,
		&i.ExternalRef, &i.Status, &i.Currency, &i.TotalCents, &i.AmountPaidCents,
		&i.Memo, &i.DueDate, &i.PayToken, &i.CreatedAt, &i.PaidAt, &i.VoidedAt, &i.Code, &i.Revision,
		&i.Brand.ID, &i.Brand.Name, &i.Brand.Email, &i.Brand.Phone, &i.Brand.Website, &i.Brand.Address,
		&i.Brand.LogoKey, &i.Brand.LogoType, &i.Brand.LogoVersion, &i.Brand.IsDefault, &i.Brand.LogoDarkKey, &sender)
	if len(sender) > 0 {
		var snap senderJSON
		if json.Unmarshal(sender, &snap) == nil {
			i.Brand.Name, i.Brand.Email, i.Brand.Phone = snap.Name, snap.Email, snap.Phone
			i.Brand.Website, i.Brand.Address, i.Brand.LogoKey = snap.Website, snap.Address, deref(snap.LogoKey)
			i.Brand.LogoDarkKey = deref(snap.LogoDarkKey)
		}
	}
	s.finishBrand(&i.Brand)
	if i.Status == InvoiceOpen {
		i.AmountDueCents = i.TotalCents - i.AmountPaidCents
	}
	i.Label = invoiceLabel(i.Code)
	if s.PublicURL != "" {
		i.PayURL = strings.TrimRight(s.PublicURL, "/") + "/pay/" + i.PayToken
	}
	return i, mapErr(err)
}

// ---- create ----

type InvoiceInput struct {
	BrandID     string  // business profile; defaults to the app's, then the default profile
	ExternalRef *string // idempotency key
	ClientRef   string  // the app's ref for the client (API)
	ClientID    string  // or ledger's client id (admin)
	Currency    string
	Memo        *string
	DueDate     *string // YYYY-MM-DD
	Lines       []LineInput
}

type LineInput struct {
	Description     string `json:"description"`
	Quantity        int64  `json:"quantity"`
	UnitAmountCents int64  `json:"unit_amount_cents"`
}

func trimOptional(p *string) *string {
	if p == nil {
		return nil
	}
	s := strings.TrimSpace(*p)
	if s == "" {
		return nil
	}
	return &s
}

func (in *InvoiceInput) validate() (total int64, err error) {
	in.ExternalRef = trimOptional(in.ExternalRef)
	if in.ExternalRef != nil {
		if err := validateRef("external_ref", *in.ExternalRef); err != nil {
			return 0, err
		}
	}
	if in.ClientID == "" {
		if err := validateRef("client_ref", in.ClientRef); err != nil {
			return 0, err
		}
	}
	if in.Currency == "" {
		in.Currency = "usd"
	}
	if in.Currency != "usd" {
		return 0, invalid("currency", "only usd is supported")
	}
	return validateBody(&in.Memo, &in.DueDate, in.Lines)
}

// validateBody checks the parts of an invoice that can be edited later, returning the total.
func validateBody(memo, dueDate **string, lines []LineInput) (total int64, err error) {
	*memo = trimOptional(*memo)
	if *memo != nil && len(**memo) > 2000 {
		return 0, invalid("memo", "memo must be 2000 characters or fewer")
	}
	*dueDate = trimOptional(*dueDate)
	if *dueDate != nil {
		if _, err := time.Parse("2006-01-02", **dueDate); err != nil {
			return 0, invalid("due_date", "due_date must be a date like 2026-12-31")
		}
	}
	if len(lines) == 0 {
		return 0, invalid("lines", "an invoice needs at least one line")
	}
	if len(lines) > 100 {
		return 0, invalid("lines", "an invoice can have at most 100 lines")
	}
	for n := range lines {
		l := &lines[n]
		field := fmt.Sprintf("lines[%d]", n)
		l.Description = strings.TrimSpace(l.Description)
		switch {
		case l.Description == "":
			return 0, invalid(field+".description", "line %d needs a description", n+1)
		case len(l.Description) > 500:
			return 0, invalid(field+".description", "line %d description must be 500 characters or fewer", n+1)
		case l.Quantity < 1 || l.Quantity > 100_000:
			return 0, invalid(field+".quantity", "line %d quantity must be between 1 and 100000", n+1)
		case l.UnitAmountCents > money.MaxCents || l.UnitAmountCents < -money.MaxCents:
			return 0, invalid(field+".unit_amount_cents", "line %d amount is too large", n+1)
		}
		amount := l.Quantity * l.UnitAmountCents
		if amount > money.MaxCents || amount < -money.MaxCents {
			return 0, invalid(field, "line %d total is too large", n+1)
		}
		total += amount
	}
	if total <= 0 {
		return 0, invalid("lines", "invoice total must be more than zero")
	}
	if total > money.MaxCents {
		return 0, invalid("lines", "invoice total is too large")
	}
	return total, nil
}

// CreateInvoice creates an open invoice. If in.ExternalRef matches an existing invoice for the app,
// that invoice is returned instead and created is false. An empty appID creates a direct invoice
// (admin only), whose client must also be direct and given by ClientID.
func (s *Store) CreateInvoice(ctx context.Context, appID string, in InvoiceInput) (inv Invoice, created bool, err error) {
	if appID == "" {
		if in.ClientID == "" {
			return Invoice{}, false, invalid("client_id", "pick a client")
		}
		in.ExternalRef = nil
	} else if !validID(appID) {
		return Invoice{}, false, ErrNotFound
	}
	total, err := in.validate()
	if err != nil {
		return Invoice{}, false, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Invoice{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if in.ExternalRef != nil {
		inv, err := s.invoiceByRef(ctx, tx, appID, *in.ExternalRef)
		if err == nil {
			return inv, false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Invoice{}, false, err
		}
	}

	var clientID string
	if in.ClientID != "" {
		if validID(in.ClientID) {
			err = tx.QueryRow(ctx, `SELECT id FROM clients WHERE id = $1 AND app_id IS NOT DISTINCT FROM $2::uuid`, in.ClientID, nullable(appID)).Scan(&clientID)
		} else {
			err = pgx.ErrNoRows
		}
		if errors.Is(mapErr(err), ErrNotFound) {
			return Invoice{}, false, invalid("client_id", "client not found for this app")
		}
	} else {
		err = tx.QueryRow(ctx, `SELECT id FROM clients WHERE app_id = $1 AND external_ref = $2`, appID, in.ClientRef).Scan(&clientID)
		if errors.Is(mapErr(err), ErrNotFound) {
			return Invoice{}, false, invalid("client_ref", "no client with external_ref %q; create it with PUT /v1/clients/{ref} first", in.ClientRef)
		}
	}
	if err != nil {
		return Invoice{}, false, err
	}

	brandID, err := brandFor(ctx, tx, appID, in.BrandID)
	if err != nil {
		return Invoice{}, false, err
	}
	sender, err := senderSnapshot(ctx, tx, brandID)
	if err != nil {
		return Invoice{}, false, err
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO invoices (app_id, client_id, external_ref, currency, total_cents, memo, due_date, pay_token, code, brand_id, sender)
		VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8, $9, $10, $11)
		ON CONFLICT (app_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING
		RETURNING id`,
		nullable(appID), clientID, in.ExternalRef, in.Currency, total, in.Memo, in.DueDate, randomToken(24), newInvoiceCode(), brandID, sender).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// A concurrent request with the same external_ref won the race.
		_ = tx.Rollback(ctx)
		inv, err := s.invoiceByRef(ctx, s.pool, appID, *in.ExternalRef)
		return inv, false, err
	}
	if err != nil {
		return Invoice{}, false, err
	}
	for n, l := range in.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO invoice_lines (invoice_id, position, description, quantity, unit_amount_cents, amount_cents)
			VALUES ($1, $2, $3, $4, $5, $6)`, id, n, l.Description, l.Quantity, l.UnitAmountCents, l.Quantity*l.UnitAmountCents); err != nil {
			return Invoice{}, false, err
		}
	}
	inv, err = s.getInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, false, err
	}
	if err := enqueue(ctx, tx, appID, "invoice.created", map[string]any{"invoice": inv}); err != nil {
		return Invoice{}, false, err
	}
	if err := logEvent(ctx, tx, logEntry{
		Action: "invoice.created", Summary: fmt.Sprintf("Created %s for %s, %s", inv.Label, inv.Client.Name, usd(inv.TotalCents)),
		InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
	}); err != nil {
		return Invoice{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Invoice{}, false, err
	}
	return inv, true, nil
}

func (s *Store) invoiceByRef(ctx context.Context, q querier, appID, ref string) (Invoice, error) {
	var id string
	if err := q.QueryRow(ctx, `SELECT id FROM invoices WHERE app_id = $1 AND external_ref = $2`, appID, ref).Scan(&id); err != nil {
		return Invoice{}, mapErr(err)
	}
	return s.getInvoice(ctx, q, appID, id)
}

// ---- read ----

// GetInvoice returns an invoice with its lines and payments. An empty appID matches any app (admin only).
func (s *Store) GetInvoice(ctx context.Context, appID, id string) (Invoice, error) {
	return s.getInvoice(ctx, s.pool, appID, id)
}

func (s *Store) getInvoice(ctx context.Context, q querier, appID, id string) (Invoice, error) {
	if !validID(id) || (appID != "" && !validID(appID)) {
		return Invoice{}, ErrNotFound
	}
	inv, err := s.scanInvoice(q.QueryRow(ctx, invoiceSelect+` WHERE i.id = $1 AND ($2 = '' OR i.app_id::text = $2)`, id, appID))
	if err != nil {
		return Invoice{}, err
	}

	rows, err := q.Query(ctx, `
		SELECT description, quantity, unit_amount_cents, amount_cents
		FROM invoice_lines WHERE invoice_id = $1 ORDER BY position`, id)
	if err != nil {
		return Invoice{}, err
	}
	inv.Lines, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Line, error) {
		var l Line
		return l, r.Scan(&l.Description, &l.Quantity, &l.UnitAmountCents, &l.AmountCents)
	})
	if err != nil {
		return Invoice{}, err
	}

	rows, err = q.Query(ctx, `SELECT `+paymentColumns+` FROM payments WHERE invoice_id = $1 ORDER BY created_at`, id)
	if err != nil {
		return Invoice{}, err
	}
	inv.Payments, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) { return scanPayment(r) })
	return inv, err
}

const paymentColumns = `id, invoice_id, method::text, amount_cents, external_ref, provider, provider_ref, note, created_at`

func scanPayment(row interface{ Scan(...any) error }) (Payment, error) {
	var p Payment
	err := row.Scan(&p.ID, &p.InvoiceID, &p.Method, &p.AmountCents, &p.ExternalRef, &p.Provider, &p.ProviderRef, &p.Note, &p.CreatedAt)
	return p, mapErr(err)
}

type InvoiceFilter struct {
	AppID         string // empty = all (admin only); DirectApp = invoices with no app
	ClientID      string
	ClientRef     string
	Status        string
	ExternalRef   string
	StartingAfter string // invoice id from the previous page
	Limit         int
}

// ListInvoices returns newest invoices first (without lines or payments), and whether more remain.
func (s *Store) ListInvoices(ctx context.Context, f InvoiceFilter) ([]Invoice, bool, error) {
	var w where
	if f.ClientID != "" && !validID(f.ClientID) {
		return nil, false, nil
	}
	switch {
	case f.AppID == DirectApp:
		w.add("i.app_id IS NULL")
	case f.AppID != "":
		if !validID(f.AppID) {
			return nil, false, nil
		}
		w.add("i.app_id = ?", f.AppID)
	}
	if f.ClientID != "" {
		w.add("i.client_id = ?", f.ClientID)
	}
	if f.ClientRef != "" {
		w.add("c.external_ref = ?", f.ClientRef)
	}
	if f.ExternalRef != "" {
		w.add("i.external_ref = ?", f.ExternalRef)
	}
	switch InvoiceStatus(f.Status) {
	case "":
	case InvoiceOpen, InvoicePaid, InvoiceVoid:
		w.add("i.status = ?::invoice_status", f.Status)
	case "overdue":
		w.add("i.status = 'open' AND i.due_date < " + utcToday)
	default:
		return nil, false, invalid("status", "status must be open, overdue, paid or void")
	}
	if f.StartingAfter != "" {
		if !validID(f.StartingAfter) {
			return nil, false, invalid("starting_after", "starting_after is not a valid id")
		}
		w.add("(i.created_at, i.id) < (SELECT created_at, id FROM invoices WHERE id = ?)", f.StartingAfter)
	}
	limit := clampLimit(f.Limit)
	rows, err := s.pool.Query(ctx, invoiceSelect+w.sql()+fmt.Sprintf(" ORDER BY i.created_at DESC, i.id DESC LIMIT %d", limit+1), w.args...)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invoice, error) { return s.scanInvoice(r) })
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// ---- state changes ----

// lockInvoice locks an invoice row for the rest of the transaction.
func lockInvoice(ctx context.Context, tx pgx.Tx, appID, id string) (appIDOut string, status InvoiceStatus, total, paid int64, err error) {
	if !validID(id) || (appID != "" && !validID(appID)) {
		return "", "", 0, 0, ErrNotFound
	}
	err = tx.QueryRow(ctx, `
		SELECT coalesce(app_id::text, ''), status::text, total_cents, amount_paid_cents FROM invoices
		WHERE id = $1 AND ($2 = '' OR app_id::text = $2) FOR UPDATE`, id, appID).
		Scan(&appIDOut, &status, &total, &paid)
	return appIDOut, status, total, paid, mapErr(err)
}

// VoidInvoice voids an open invoice with no payments. Voiding a void invoice is a no-op.
func (s *Store) VoidInvoice(ctx context.Context, appID, id string) (Invoice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Invoice{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	owner, status, _, paid, err := lockInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, err
	}
	switch {
	case status == InvoiceVoid:
		return s.getInvoice(ctx, tx, appID, id)
	case status == InvoicePaid:
		return Invoice{}, &StateError{"invoice is paid and can't be voided"}
	case paid > 0:
		return Invoice{}, &StateError{"invoice has payments recorded and can't be voided"}
	}
	if _, err := tx.Exec(ctx, `UPDATE invoices SET status = 'void', voided_at = now() WHERE id = $1`, id); err != nil {
		return Invoice{}, err
	}
	inv, err := s.getInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, err
	}
	if err := enqueue(ctx, tx, owner, "invoice.voided", map[string]any{"invoice": inv}); err != nil {
		return Invoice{}, err
	}
	if err := logEvent(ctx, tx, logEntry{Action: "invoice.voided", Summary: "Voided " + inv.Label,
		InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID}); err != nil {
		return Invoice{}, err
	}
	return inv, tx.Commit(ctx)
}

type PaymentInput struct {
	Method      string
	AmountCents int64
	Note        *string
	ExternalRef *string // idempotency key, unique per invoice
}

var manualMethods = []string{"cash", "venmo", "other"}

// RecordPayment records a manual payment against an open invoice, marking it paid once the
// total is covered. A repeated ExternalRef returns the original payment with created false.
func (s *Store) RecordPayment(ctx context.Context, appID, invoiceID string, in PaymentInput) (Payment, bool, error) {
	switch {
	case in.Method == "card":
		return Payment{}, false, invalid("method", "card payments are recorded automatically from Stripe")
	case !slices.Contains(manualMethods, in.Method):
		return Payment{}, false, invalid("method", "method must be cash, venmo or other")
	}
	return s.recordPayment(ctx, appID, invoiceID, in)
}

// ApplyCredit settles part or all of an invoice without the client paying (admin only).
// It's recorded like a payment with method "credit"; the note is the reason shown on the invoice.
func (s *Store) ApplyCredit(ctx context.Context, invoiceID string, amountCents int64, reason *string) (Payment, error) {
	p, _, err := s.recordPayment(ctx, "", invoiceID, PaymentInput{Method: "credit", AmountCents: amountCents, Note: reason})
	return p, err
}

func (s *Store) recordPayment(ctx context.Context, appID, invoiceID string, in PaymentInput) (Payment, bool, error) {
	switch {
	case in.AmountCents <= 0:
		return Payment{}, false, invalid("amount_cents", "amount must be more than zero")
	case in.AmountCents > money.MaxCents:
		return Payment{}, false, invalid("amount_cents", "amount is too large")
	}
	in.Note = trimOptional(in.Note)
	if in.Note != nil && len(*in.Note) > 1000 {
		return Payment{}, false, invalid("note", "note must be 1000 characters or fewer")
	}
	in.ExternalRef = trimOptional(in.ExternalRef)
	if in.ExternalRef != nil {
		if err := validateRef("external_ref", *in.ExternalRef); err != nil {
			return Payment{}, false, err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Payment{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	owner, status, total, paid, err := lockInvoice(ctx, tx, appID, invoiceID)
	if err != nil {
		return Payment{}, false, err
	}
	if in.ExternalRef != nil {
		p, err := scanPayment(tx.QueryRow(ctx, `SELECT `+paymentColumns+` FROM payments WHERE invoice_id = $1 AND external_ref = $2`, invoiceID, *in.ExternalRef))
		if err == nil {
			return p, false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Payment{}, false, err
		}
	}
	switch status {
	case InvoiceVoid:
		return Payment{}, false, &StateError{"invoice is void"}
	case InvoicePaid:
		return Payment{}, false, &StateError{"invoice is already paid in full"}
	}
	if due := total - paid; in.AmountCents > due {
		return Payment{}, false, invalid("amount_cents", "amount is more than the %s still due", money.Format(due))
	}

	p, err := scanPayment(tx.QueryRow(ctx, `
		INSERT INTO payments (invoice_id, method, amount_cents, note, external_ref)
		VALUES ($1, $2::payment_method, $3, $4, $5)
		RETURNING `+paymentColumns, invoiceID, in.Method, in.AmountCents, in.Note, in.ExternalRef))
	if err != nil {
		return Payment{}, false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE invoices SET
			amount_paid_cents = amount_paid_cents + $2,
			status  = CASE WHEN amount_paid_cents + $2 >= total_cents THEN 'paid'::invoice_status ELSE status END,
			paid_at = CASE WHEN amount_paid_cents + $2 >= total_cents THEN now() ELSE paid_at END
		WHERE id = $1`, invoiceID, in.AmountCents); err != nil {
		return Payment{}, false, err
	}

	inv, err := s.getInvoice(ctx, tx, appID, invoiceID)
	if err != nil {
		return Payment{}, false, err
	}
	if err := enqueue(ctx, tx, owner, "payment.created", map[string]any{"payment": p, "invoice": inv}); err != nil {
		return Payment{}, false, err
	}
	if err := logPayment(ctx, tx, inv, p); err != nil {
		return Payment{}, false, err
	}
	if inv.Status == InvoicePaid {
		if err := enqueue(ctx, tx, owner, "invoice.paid", map[string]any{"invoice": inv}); err != nil {
			return Payment{}, false, err
		}
		if err := logPaid(ctx, tx, inv); err != nil {
			return Payment{}, false, err
		}
	}
	return p, true, tx.Commit(ctx)
}

// enqueue queues an outbound webhook for the app, if it has a webhook URL configured.
// Direct invoices (empty appID) have no one to notify.
func enqueue(ctx context.Context, q querier, appID, eventType string, data any) error {
	if appID == "" {
		return nil
	}
	payload, err := json.Marshal(map[string]any{"type": eventType, "created_at": time.Now().UTC(), "data": data})
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `
		INSERT INTO webhook_deliveries (app_id, type, payload)
		SELECT id, $2, $3 FROM apps WHERE id = $1 AND webhook_url IS NOT NULL`, appID, eventType, payload)
	return err
}

// utcToday is today's date in UTC, matching Invoice.Overdue.
const utcToday = "(now() AT TIME ZONE 'UTC')::date"

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// invoiceLabel formats a code for people: 7KQ49XWM -> INV-7KQ4-9XWM.
func invoiceLabel(code string) string {
	var b strings.Builder
	b.WriteString("INV")
	for i := 0; i < len(code); i += 4 {
		b.WriteByte('-')
		b.WriteString(code[i:min(i+4, len(code))])
	}
	return b.String()
}

// newInvoiceCode returns 12 random Crockford base32 characters (60 bits; no I, L, O or U).
func newInvoiceCode() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[b[i]&31]
	}
	return string(b)
}

func usd(c int64) string { return money.Format(c) }

// InvoiceEdit is what can change on an open invoice. The client and app can't change.
type InvoiceEdit struct {
	Memo    *string
	DueDate *string
	Lines   []LineInput
	// IfRevision, when set, makes the edit fail unless the invoice is still at that revision.
	IfRevision int
	// BrandID, when set, changes which business profile the invoice is from (and refreshes
	// the sender details from it).
	BrandID *string
	// RefreshSender re-copies the current profile's details onto the invoice. Otherwise the
	// details stay as they were when the invoice was issued.
	RefreshSender bool
}

// UpdateInvoice replaces an open invoice's lines, memo and due date and bumps its revision.
// An empty appID allows any invoice (admin). The new total can't be less than what's already
// been paid; if it equals it, the invoice becomes paid.
func (s *Store) UpdateInvoice(ctx context.Context, appID, id string, in InvoiceEdit) (Invoice, error) {
	total, err := validateBody(&in.Memo, &in.DueDate, in.Lines)
	if err != nil {
		return Invoice{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Invoice{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	before, err := s.getInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, err
	}
	owner, status, _, paid, err := lockInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, err
	}
	if status != InvoiceOpen {
		return Invoice{}, &StateError{fmt.Sprintf("only open invoices can be edited; this one is %s", status)}
	}
	if in.IfRevision != 0 && in.IfRevision != before.Revision {
		return Invoice{}, &StateError{fmt.Sprintf("the invoice is at revision %d, not %d; fetch it again before editing", before.Revision, in.IfRevision)}
	}
	if total < paid {
		return Invoice{}, invalid("lines", "the total can't be less than the %s already paid", money.Format(paid))
	}
	if (in.BrandID != nil && *in.BrandID != before.Brand.ID) || in.RefreshSender {
		requested := before.Brand.ID
		if in.BrandID != nil {
			requested = *in.BrandID
		}
		brandID, err := brandFor(ctx, tx, owner, requested)
		if err != nil {
			return Invoice{}, err
		}
		sender, err := senderSnapshot(ctx, tx, brandID)
		if err != nil {
			return Invoice{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE invoices SET brand_id = $2, sender = $3 WHERE id = $1`, id, brandID, sender); err != nil {
			return Invoice{}, err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE invoices SET total_cents = $2, memo = $3, due_date = $4::date, revision = revision + 1,
			status  = CASE WHEN $2 <= amount_paid_cents THEN 'paid'::invoice_status ELSE status END,
			paid_at = CASE WHEN $2 <= amount_paid_cents THEN now() ELSE paid_at END
		WHERE id = $1`, id, total, in.Memo, in.DueDate); err != nil {
		return Invoice{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM invoice_lines WHERE invoice_id = $1`, id); err != nil {
		return Invoice{}, err
	}
	for n, l := range in.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO invoice_lines (invoice_id, position, description, quantity, unit_amount_cents, amount_cents)
			VALUES ($1, $2, $3, $4, $5, $6)`, id, n, l.Description, l.Quantity, l.UnitAmountCents, l.Quantity*l.UnitAmountCents); err != nil {
			return Invoice{}, err
		}
	}

	inv, err := s.getInvoice(ctx, tx, appID, id)
	if err != nil {
		return Invoice{}, err
	}
	if err := enqueue(ctx, tx, owner, "invoice.updated", map[string]any{"invoice": inv}); err != nil {
		return Invoice{}, err
	}
	if err := logEvent(ctx, tx, logEntry{
		Action: "invoice.updated", Summary: describeEdit(before, inv),
		InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
		Data: map[string]any{"revision": inv.Revision, "before": invoiceSnapshot(before), "after": invoiceSnapshot(inv)},
	}); err != nil {
		return Invoice{}, err
	}
	if inv.Status == InvoicePaid {
		if err := enqueue(ctx, tx, owner, "invoice.paid", map[string]any{"invoice": inv}); err != nil {
			return Invoice{}, err
		}
		if err := logPaid(ctx, tx, inv); err != nil {
			return Invoice{}, err
		}
	}
	return inv, tx.Commit(ctx)
}

func logPayment(ctx context.Context, q querier, inv Invoice, p Payment) error {
	e := logEntry{Action: "payment.recorded", InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID,
		Data: map[string]any{"payment_id": p.ID, "method": p.Method, "amount_cents": p.AmountCents}}
	switch p.Method {
	case "credit":
		e.Action = "credit.applied"
		e.Summary = "Applied a credit of " + usd(p.AmountCents)
		if p.Note != nil {
			e.Summary += ": " + *p.Note
		}
	case "card":
		e.Summary = "Card payment of " + usd(p.AmountCents)
	default:
		e.Summary = fmt.Sprintf("Recorded a %s payment of %s", methodName(p.Method), usd(p.AmountCents))
	}
	return logEvent(ctx, q, e)
}

func logPaid(ctx context.Context, q querier, inv Invoice) error {
	return logEvent(ctx, q, logEntry{Action: "invoice.paid", Summary: inv.Label + " is paid in full",
		InvoiceID: inv.ID, ClientID: inv.Client.ID, AppID: inv.AppID})
}

func methodName(m string) string {
	switch m {
	case "venmo":
		return "Venmo"
	case "cash":
		return "cash"
	case "card":
		return "card"
	}
	return "other"
}

// describeEdit summarizes what changed, e.g. "Revised to rev 2: total $81.00 → $85.50, due date".
func describeEdit(before, after Invoice) string {
	var changes []string
	if before.TotalCents != after.TotalCents {
		changes = append(changes, fmt.Sprintf("total %s → %s", usd(before.TotalCents), usd(after.TotalCents)))
	}
	if !slices.Equal(before.Lines, after.Lines) && before.TotalCents == after.TotalCents {
		changes = append(changes, "line items")
	}
	if deref(before.DueDate) != deref(after.DueDate) {
		changes = append(changes, "due date")
	}
	if deref(before.Memo) != deref(after.Memo) {
		changes = append(changes, "notes")
	}
	if before.Brand.ID != after.Brand.ID {
		changes = append(changes, "from "+after.Brand.Name)
	} else if !sameSender(before.Brand, after.Brand) {
		changes = append(changes, "sender details refreshed")
	}
	summary := fmt.Sprintf("Revised %s to rev %d", after.Label, after.Revision)
	if len(changes) > 0 {
		summary += ": " + strings.Join(changes, ", ")
	}
	return summary
}

func invoiceSnapshot(i Invoice) map[string]any {
	return map[string]any{"total_cents": i.TotalCents, "memo": i.Memo, "due_date": i.DueDate, "lines": i.Lines}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
