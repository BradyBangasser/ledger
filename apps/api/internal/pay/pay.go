// Package pay serves the public invoice page at /pay/{token} and receives Stripe webhooks.
package pay

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/money"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/stripe"
	"github.com/bbangasser/ledger/apps/api/internal/ui"
)

//go:embed templates/*.html
var templateFS embed.FS

type Config struct {
	BusinessName  string
	BusinessEmail string
	PublicURL     string
	// Stripe is nil when card payments are off.
	Stripe              *stripe.Client
	StripeWebhookSecret string
	// VenmoHandle is blank when Venmo is off.
	VenmoHandle string
	// Files holds the uploaded logo.
	Files files.Store
}

type Pay struct {
	store *store.Store
	cfg   Config
	page  *template.Template
	now   func() time.Time
}

func New(st *store.Store, cfg Config) (*Pay, error) {
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	cfg.VenmoHandle = strings.TrimPrefix(strings.TrimSpace(cfg.VenmoHandle), "@")
	page, err := template.New("pay").Funcs(ui.Funcs()).ParseFS(templateFS, "templates/pay.html")
	if err == nil {
		page, err = page.ParseFS(ui.Templates, "templates/*.html")
	}
	if err != nil {
		return nil, err
	}
	return &Pay{store: st, cfg: cfg, page: page, now: time.Now}, nil
}

func (p *Pay) Register(mux *http.ServeMux) {
	mux.Handle("GET /pay/{token}", headers(http.HandlerFunc(p.show)))
	mux.HandleFunc("GET /branding/{path...}", p.logo)
	mux.HandleFunc("GET /e/{email}/open.gif", p.emailOpened)
	mux.Handle("POST /pay/{token}/checkout", headers(http.NewCrossOriginProtection().Handler(http.HandlerFunc(p.checkout))))
	if p.cfg.Stripe != nil {
		mux.HandleFunc("POST /webhooks/stripe", p.stripeWebhook)
	}
}

// headers keeps the token-bearing URL out of Referer headers, caches and frames.
func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		h.ServeHTTP(w, r)
	})
}

type view struct {
	PDFName     string // file name for a saved PDF, without spaces
	Brand       store.Brand
	Invoice     store.Invoice
	Overdue     bool
	CardEnabled bool
	VenmoURL    string
	Checkout    string // "success" or "cancel" after returning from Stripe
	PollNext    int    // >0: reload with ?n=PollNext to wait for the Stripe webhook
	Error       string
}

// invoice loads an invoice by pay token, filling in the configured business when no profile exists.
func (p *Pay) invoice(r *http.Request) (store.Invoice, error) {
	inv, err := p.store.GetInvoiceByToken(r.Context(), r.PathValue("token"))
	if err == nil && inv.Brand.Name == "" {
		inv.Brand.Name = p.cfg.BusinessName
		if p.cfg.BusinessEmail != "" {
			inv.Brand.Email = &p.cfg.BusinessEmail
		}
	}
	return inv, err
}

func (p *Pay) show(w http.ResponseWriter, r *http.Request) {
	inv, err := p.invoice(r)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "This payment link isn't valid. Check the link you were sent.", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("pay page", "err", err)
		http.Error(w, "Something went wrong. Please try again shortly.", http.StatusInternalServerError)
		return
	}
	if r.URL.Query().Get("preview") == "" {
		if m := r.URL.Query().Get("m"); m != "" {
			if err := p.store.RecordEmailClick(r.Context(), m, inv.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				slog.Warn("record email click", "err", err)
			}
		}
		if err := p.store.LogInvoiceViewed(r.Context(), inv); err != nil {
			slog.Warn("log invoice view", "err", err)
		}
	}
	p.render(w, r, http.StatusOK, inv, "")
}

const maxPolls = 10

func (p *Pay) render(w http.ResponseWriter, r *http.Request, status int, inv store.Invoice, errMsg string) {
	v := view{
		PDFName:     PDFName(inv.Brand.Name, inv),
		Brand:       inv.Brand,
		Invoice:     inv,
		Overdue:     inv.Overdue(p.now()),
		CardEnabled: p.cfg.Stripe != nil,
		Error:       errMsg,
	}
	if c := r.URL.Query().Get("checkout"); c == "success" || c == "cancel" {
		v.Checkout = c
	}
	if v.Checkout == "success" && inv.Status == store.InvoiceOpen {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n < maxPolls {
			v.PollNext = n + 1
		}
	}
	if p.cfg.VenmoHandle != "" && inv.Status == store.InvoiceOpen {
		q := url.Values{"txn": {"pay"}, "amount": {money.Input(inv.AmountDueCents)}, "note": {inv.Label + " " + inv.Brand.Name}}
		v.VenmoURL = "https://venmo.com/" + url.PathEscape(p.cfg.VenmoHandle) + "?" + q.Encode()
	}

	var buf bytes.Buffer
	if err := p.page.ExecuteTemplate(&buf, "pay.html", v); err != nil {
		slog.Error("render pay page", "err", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (p *Pay) checkout(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	back := "/pay/" + url.PathEscape(token)
	if p.cfg.Stripe == nil {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	inv, err := p.invoice(r)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Error("checkout", "err", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	if inv.Status != store.InvoiceOpen || inv.AmountDueCents <= 0 {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	base := p.cfg.PublicURL + back
	session, err := p.cfg.Stripe.CreateCheckoutSession(r.Context(), stripe.CheckoutParams{
		InvoiceID:     inv.ID,
		Description:   inv.Label + " · " + inv.Brand.Name,
		Currency:      inv.Currency,
		AmountCents:   inv.AmountDueCents,
		CustomerEmail: inv.Client.Email,
		SuccessURL:    base + "?checkout=success",
		CancelURL:     base + "?checkout=cancel",
	})
	if err != nil {
		slog.Error("create checkout session", "invoice", inv.Label, "err", err)
		p.render(w, r, http.StatusBadGateway, inv, "Card payments aren't available right now. Please try again in a few minutes.")
		return
	}
	_ = p.store.LogCheckoutStarted(r.Context(), inv, inv.AmountDueCents)
	http.Redirect(w, r, session.URL, http.StatusSeeOther)
}

func (p *Pay) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := stripe.VerifySignature(body, r.Header.Get("Stripe-Signature"), p.cfg.StripeWebhookSecret, p.now(), 5*time.Minute); err != nil {
		slog.Warn("stripe webhook rejected", "err", err)
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	var ev stripe.Event
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" {
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}

	var pay *store.ProviderPayment
	switch ev.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		var s stripe.CheckoutSession
		if err := json.Unmarshal(ev.Data.Object, &s); err != nil {
			http.Error(w, "invalid checkout session", http.StatusBadRequest)
			return
		}
		// Delayed methods complete with "unpaid" and succeed later in a separate event.
		if s.PaymentStatus == "paid" {
			ref := s.PaymentIntent
			if ref == "" {
				ref = s.ID
			}
			pay = &store.ProviderPayment{
				InvoiceID: s.Metadata["invoice_id"], Method: "card", AmountCents: s.AmountTotal,
				Provider: "stripe", ProviderRef: ref,
			}
		}
	}

	dup, err := p.store.ApplyProviderEvent(store.WithActor(r.Context(), store.ActorStripe), "stripe", ev.ID, ev.Type, body, pay)
	if err != nil {
		slog.Error("apply stripe event", "event", ev.ID, "type", ev.Type, "err", err)
		http.Error(w, "failed to process event", http.StatusInternalServerError) // Stripe will retry
		return
	}
	slog.Info("stripe event", "event", ev.ID, "type", ev.Type, "duplicate", dup, "payment", pay != nil)
	w.WriteHeader(http.StatusOK)
}

// logo serves an uploaded logo from the file store. Logos are public (they appear on invoices)
// and immutable: every upload gets a new key, so they can be cached forever.
func (p *Pay) logo(w http.ResponseWriter, r *http.Request) {
	rest := r.PathValue("path")
	if p.cfg.Files == nil || rest == "" || strings.Contains(rest, "..") {
		http.NotFound(w, r)
		return
	}
	src, err := p.cfg.Files.Open(r.Context(), "branding/"+rest)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer src.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(src, head)
	head = head[:n]
	ctype := files.Sniff(rest, head)
	if !strings.HasPrefix(ctype, "image/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// SVGs can carry scripts; this keeps them inert if opened directly.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(head)
	_, _ = io.Copy(w, src)
}

// PDFName is the file name for a saved invoice, e.g.
// Brady-Bangasser_INV-KHZD-PF4B-7QX2-rev2_Priya-Natarajan. No spaces or punctuation that file
// systems or email clients mangle.
func PDFName(business string, inv store.Invoice) string {
	label := inv.Label
	if inv.Revision > 1 {
		label += fmt.Sprintf("-rev%d", inv.Revision)
	}
	parts := []string{slug(business), label, slug(inv.Client.Name)}
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "_")
}

// slug turns "Brady Bangasser" into "Brady-Bangasser", keeping letters and digits only.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		} else {
			dash = true
		}
	}
	return b.String()
}

// transparentGIF is a 1x1 transparent image used to notice when an invoice email is opened.
var transparentGIF = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\x00\x00\x00!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

func (p *Pay) emailOpened(w http.ResponseWriter, r *http.Request) {
	if err := p.store.RecordEmailOpen(r.Context(), r.PathValue("email")); err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Warn("record email open", "err", err)
	}
	w.Header().Set("Content-Type", "image/gif")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	_, _ = w.Write(transparentGIF)
}
