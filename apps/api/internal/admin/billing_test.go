package admin

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

type harness struct {
	t   *testing.T
	srv *httptest.Server
	c   *http.Client
}

func newHarness(t *testing.T, st *store.Store) *harness {
	adm, err := New(st, Config{Password: "pw", SessionKey: []byte("k"), BusinessName: "Test", PublicURL: "https://ledger.test"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	adm.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	h := &harness{t, srv, &http.Client{Jar: jar}}
	h.post("/admin/login", url.Values{"password": {"pw"}})
	return h
}

func (h *harness) do(resp *http.Response, err error) (int, string, string) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, resp.Request.URL.Path, string(b)
}

func (h *harness) post(path string, form url.Values) (int, string, string) {
	h.t.Helper()
	return h.do(h.c.PostForm(h.srv.URL+path, form))
}

func (h *harness) get(path string) (int, string, string) {
	h.t.Helper()
	return h.do(h.c.Get(h.srv.URL + path))
}

func TestBillingPages(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "boozasser"})
	h := newHarness(t, st)

	// Create a client from the UI; the ref is generated when left blank.
	status, path, body := h.post("/admin/clients", url.Values{"app": {app.ID}, "name": {"Sam Smith"}, "email": {"sam@example.com"}})
	if status != 200 || !strings.HasPrefix(path, "/admin/clients/") || !strings.Contains(body, "admin-") {
		t.Fatalf("create client: %d %s", status, path)
	}
	clientID := strings.TrimPrefix(path, "/admin/clients/")
	if status, _, body := h.post("/admin/clients", url.Values{"app": {app.ID}, "name": {"X"}, "email": {"nope"}}); status != 422 || !strings.Contains(body, "not a valid address") {
		t.Fatalf("bad email: %d", status)
	}

	// New invoice: blank rows ignored, discount line allowed, bad price rejected with the form kept.
	_, _, body = h.get("/admin/invoices/new?client=" + clientID)
	if !strings.Contains(body, `<optgroup label="boozasser">`) || !strings.Contains(body, `selected>Sam Smith`) {
		t.Fatal("new invoice page should preselect the client")
	}
	lines := url.Values{
		"client":           {clientID},
		"memo":             {"October"},
		"due_date":         {"2026-01-15"},
		"line_description": {"Dues", "", "Discount", ""},
		"line_quantity":    {"2", "", "", ""},
		"line_price":       {"$25", "", "-5.50", ""},
	}
	bad := url.Values{}
	for k, v := range lines {
		bad[k] = v
	}
	bad["line_price"] = []string{"twelve", "", "", ""}
	if status, _, body := h.post("/admin/invoices", bad); status != 422 || !strings.Contains(body, "Line 1: enter a price") || !strings.Contains(body, `value="twelve"`) {
		t.Fatalf("bad price: %d", status)
	}
	status, path, body = h.post("/admin/invoices", lines)
	if status != 200 || !strings.Contains(body, "Invoice created") {
		t.Fatalf("create invoice: %d", status)
	}
	invPath := path
	for _, want := range []string{"$44.50", "Discount", "-$5.50", "https://ledger.test/pay/", "overdue", `value="44.50"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice page missing %q", want)
		}
	}

	// Payments: overpay rejected, partial accepted, void blocked, then paid in full.
	if status, _, body := h.post(invPath+"/payments", url.Values{"method": {"cash"}, "amount": {"50"}}); status != 422 || !strings.Contains(body, "more than the $44.50 still due") {
		t.Fatalf("overpay: %d", status)
	}
	if status, _, body = h.post(invPath+"/payments", url.Values{"method": {"venmo"}, "amount": {"20"}, "note": {"@sam"}}); status != 200 || !strings.Contains(body, "Payment recorded") || !strings.Contains(body, `value="24.50"`) {
		t.Fatalf("partial payment: %d", status)
	}
	if strings.Contains(body, "Void invoice") {
		t.Fatal("void should be hidden once payments exist")
	}
	if status, _, _ := h.post(invPath+"/void", nil); status != 409 {
		t.Fatalf("void with payments: %d", status)
	}
	_, _, body = h.post(invPath+"/payments", url.Values{"method": {"cash"}, "amount": {"24.50"}})
	if !strings.Contains(body, `badge paid`) || strings.Contains(body, "Record a payment") {
		t.Fatal("invoice should be paid")
	}

	// Void a second invoice.
	_, path, _ = h.post("/admin/invoices", url.Values{"client": {clientID}, "line_description": {"Fee"}, "line_price": {"10"}})
	if _, _, body := h.post(path+"/void", nil); !strings.Contains(body, "Invoice voided") || !strings.Contains(body, "badge void") {
		t.Fatal("void failed")
	}

	// A card payment arriving after the void is flagged for refund and links to Stripe.
	voidedID := strings.TrimPrefix(path, "/admin/invoices/")
	if _, err := st.ApplyProviderEvent(ctx, "stripe", "evt_late", "checkout.session.completed", []byte(`{}`),
		&store.ProviderPayment{InvoiceID: voidedID, Method: "card", AmountCents: 1000, Provider: "stripe", ProviderRef: "pi_late"}); err != nil {
		t.Fatal(err)
	}
	if _, _, body := h.get(path); !strings.Contains(body, "Refund due: $10.00") || !strings.Contains(body, "dashboard.stripe.com/payments/pi_late") {
		t.Fatal("refund warning / Stripe link missing")
	}

	// Lists and filters.
	_, _, body = h.get("/admin/invoices?status=paid")
	if strings.Count(body, `">INV-`) != 1 {
		t.Fatal("status filter should show one paid invoice")
	}
	_, _, body = h.get("/admin/clients?q=smith")
	if !strings.Contains(body, "Sam Smith") {
		t.Fatal("client search")
	}
	if status, _, _ := h.get("/admin/invoices/not-a-uuid"); status != 404 {
		t.Fatalf("missing invoice: %d", status)
	}
	if status, _, body := h.get("/admin/clients/" + clientID); status != 200 || strings.Count(body, `">INV-`) != 2 {
		t.Fatalf("client page: %d", status)
	}
}
