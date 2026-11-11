package pay

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/stripe"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

const whsec = "whsec_test"

// fakeStripe records checkout session requests.
type fakeStripe struct {
	mu   sync.Mutex
	last url.Values
	fail bool
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		http.Error(w, `{"error":{"message":"down"}}`, 500)
		return
	}
	b, _ := io.ReadAll(r.Body)
	f.last, _ = url.ParseQuery(string(b))
	fmt.Fprint(w, `{"id":"cs_test_1","url":"https://checkout.stripe.test/cs_test_1"}`)
}

func TestPayFlow(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	st.PublicURL = "https://ledger.test"
	ctx := t.Context()

	hook := "https://booz.example/hook"
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "boozasser", WebhookURL: &hook})
	email := "sam@example.com"
	st.UpsertClient(ctx, app.ID, "p1", store.ClientInput{Name: "Sam", Email: &email})
	inv, _, err := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p1", Lines: []store.LineInput{
		{Description: "Dues", Quantity: 1, UnitAmountCents: 5000},
		{Description: "Discount", Quantity: 1, UnitAmountCents: -550},
	}})
	if err != nil {
		t.Fatal(err)
	}

	fake := &fakeStripe{}
	stripeSrv := httptest.NewServer(fake)
	defer stripeSrv.Close()

	p, err := New(st, Config{
		BusinessName: "Brady", PublicURL: "https://ledger.test/",
		Stripe: &stripe.Client{SecretKey: "sk_test", BaseURL: stripeSrv.URL}, StripeWebhookSecret: whsec,
		VenmoHandle: "@brady-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	p.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	get := func(path string) (int, string, http.Header) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b), resp.Header
	}
	checkout := func() (int, string) {
		t.Helper()
		resp, err := noRedirect.Post(srv.URL+"/pay/"+inv.PayToken+"/checkout", "application/x-www-form-urlencoded", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	webhook := func(body, sig string) int {
		t.Helper()
		if sig == "" {
			ts := time.Now().Unix()
			sig = fmt.Sprintf("t=%d,v1=%s", ts, stripe.Sign([]byte(body), whsec, ts))
		}
		req, _ := http.NewRequest("POST", srv.URL+"/webhooks/stripe", strings.NewReader(body))
		req.Header.Set("Stripe-Signature", sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	session := func(evID, evType, invoiceID, status, pi string, amount int64) string {
		return fmt.Sprintf(`{"id":%q,"type":%q,"data":{"object":{"id":"cs_x","payment_status":%q,"amount_total":%d,"currency":"usd","payment_intent":%q,"metadata":{"invoice_id":%q}}}}`,
			evID, evType, status, amount, pi, invoiceID)
	}
	payments := func(id string) int {
		var n int
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM payments WHERE invoice_id = $1`, id).Scan(&n)
		return n
	}

	// The page.
	if status, _, _ := get("/pay/not-a-real-token"); status != 404 {
		t.Fatalf("bad token: %d", status)
	}
	status, body, hdr := get("/pay/" + inv.PayToken)
	if status != 200 || hdr.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("pay page: %d %v", status, hdr)
	}
	// Saved PDFs get a descriptive name; QR codes link to the page; client views are logged
	// (but not admin previews).
	if !strings.Contains(body, `data-pdf-name="Brady_`+inv.Label+`_Sam"`) || strings.Count(body, `<svg class="qr"`) != 2 {
		t.Fatal("title or QR codes missing")
	}
	get("/pay/" + inv.PayToken + "?preview=1")
	if views, _, _ := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv.ID, Category: "invoice"}); len(views) != 2 || views[0].Action != "invoice.viewed" {
		t.Fatalf("view events: %+v", views)
	}
	for _, want := range []string{"$44.50", "Pay $44.50 by card", "https://venmo.com/brady-b?", "amount=44.50", "note=" + inv.Label, "<dd>Sam</dd>", "-$5.50"} {
		if !strings.Contains(body, want) {
			t.Fatalf("pay page missing %q", want)
		}
	}

	// A partial manual payment, then checkout charges only what's left.
	if _, _, err := st.RecordPayment(ctx, "", inv.ID, store.PaymentInput{Method: "cash", AmountCents: 1000}); err != nil {
		t.Fatal(err)
	}
	status, loc := checkout()
	if status != 303 || loc != "https://checkout.stripe.test/cs_test_1" {
		t.Fatalf("checkout: %d %s", status, loc)
	}
	if fake.last.Get("line_items[0][price_data][unit_amount]") != "3450" || fake.last.Get("customer_email") != email ||
		fake.last.Get("success_url") != "https://ledger.test/pay/"+inv.PayToken+"?checkout=success" {
		t.Fatalf("checkout params: %v", fake.last)
	}

	// Returning from Stripe before the webhook: the page polls, then gives up after a while.
	_, body, _ = get("/pay/" + inv.PayToken + "?checkout=success")
	if !strings.Contains(body, "Confirming your payment") || !strings.Contains(body, "n=1") {
		t.Fatal("should poll while waiting for the webhook")
	}
	_, body, _ = get("/pay/" + inv.PayToken + "?checkout=success&n=10")
	if strings.Contains(body, "location.replace") || !strings.Contains(body, "still being confirmed") {
		t.Fatal("should stop polling")
	}

	// Webhooks.
	paid := session("evt_1", "checkout.session.completed", inv.ID, "paid", "pi_1", 3450)
	if code := webhook(paid, "t=1,v1=deadbeef"); code != 400 {
		t.Fatalf("bad signature: %d", code)
	}
	if code := webhook(paid, ""); code != 200 {
		t.Fatalf("webhook: %d", code)
	}
	got, _ := st.GetInvoice(ctx, "", inv.ID)
	if got.Status != store.InvoicePaid || got.AmountPaidCents != 4450 || got.RefundDueCents() != 0 {
		t.Fatalf("after webhook: %+v", got)
	}
	card := got.Payments[1]
	if card.Method != "card" || *card.Provider != "stripe" || *card.ProviderRef != "pi_1" {
		t.Fatalf("card payment: %+v", card)
	}
	// Replays and a second event for the same payment intent don't double-count.
	webhook(paid, "")
	webhook(session("evt_2", "checkout.session.async_payment_succeeded", inv.ID, "paid", "pi_1", 3450), "")
	if n := payments(inv.ID); n != 2 {
		t.Fatalf("payments after replay: %d", n)
	}

	_, body, _ = get("/pay/" + inv.PayToken + "?checkout=success")
	if !strings.Contains(body, "Payment received") || strings.Contains(body, "by card") {
		t.Fatal("paid page")
	}
	if status, loc := checkout(); status != 303 || !strings.HasSuffix(loc, "/pay/"+inv.PayToken) {
		t.Fatalf("checkout on paid invoice: %d %s", status, loc)
	}

	// Events we don't act on are stored and acknowledged.
	if code := webhook(session("evt_3", "checkout.session.completed", inv.ID, "unpaid", "pi_2", 100), ""); code != 200 {
		t.Fatal(code)
	}
	if code := webhook(session("evt_4", "checkout.session.completed", "00000000-0000-0000-0000-000000000000", "paid", "pi_3", 100), ""); code != 200 {
		t.Fatal(code)
	}
	if code := webhook(`{"id":"evt_5","type":"charge.refunded","data":{"object":{}}}`, ""); code != 200 {
		t.Fatal(code)
	}
	var events int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM provider_events`).Scan(&events)
	if events != 5 || payments(inv.ID) != 2 {
		t.Fatalf("events %d, payments %d", events, payments(inv.ID))
	}

	// A card payment that lands after the invoice was voided is kept and flagged for refund.
	inv2, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p1", Lines: []store.LineInput{{Description: "Fee", Quantity: 1, UnitAmountCents: 2000}}})
	if _, err := st.VoidInvoice(ctx, "", inv2.ID); err != nil {
		t.Fatal(err)
	}
	webhook(session("evt_6", "checkout.session.completed", inv2.ID, "paid", "pi_4", 2000), "")
	got, _ = st.GetInvoice(ctx, "", inv2.ID)
	if got.Status != store.InvoiceVoid || got.RefundDueCents() != 2000 {
		t.Fatalf("late payment on void invoice: %+v", got)
	}
	if _, body, _ := get("/pay/" + inv2.PayToken); !strings.Contains(body, "Canceled") {
		t.Fatal("void page")
	}

	// Outbound webhooks queued for the app.
	var paidEvents int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE type = 'invoice.paid'`).Scan(&paidEvents)
	if paidEvents != 1 {
		t.Fatalf("invoice.paid events: %d", paidEvents)
	}

	// Stripe being down shows a friendly error.
	inv3, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p1", Lines: []store.LineInput{{Description: "Fee", Quantity: 1, UnitAmountCents: 100}}})
	fake.fail = true
	resp, _ := noRedirect.Post(srv.URL+"/pay/"+inv3.PayToken+"/checkout", "", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(b), "aren&#39;t available right now") {
		t.Fatalf("stripe down: %d", resp.StatusCode)
	}
}

func TestNoPaymentMethods(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "a"})
	st.UpsertClient(ctx, app.ID, "p", store.ClientInput{Name: "P"})
	inv, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: []store.LineInput{{Description: "x", Quantity: 1, UnitAmountCents: 100}}})

	p, _ := New(st, Config{BusinessName: "Brady", PublicURL: "https://ledger.test"})
	mux := http.NewServeMux()
	p.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/pay/"+inv.PayToken, nil))
	if body := rec.Body.String(); strings.Contains(body, "by card") || strings.Contains(body, "Venmo") || !strings.Contains(body, "Contact Brady to arrange payment") {
		t.Fatal("no payment options should be offered")
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/webhooks/stripe", nil))
	if rec.Code != 404 && rec.Code != 405 {
		t.Fatalf("stripe webhook should not be mounted: %d", rec.Code)
	}
}

func TestPDFName(t *testing.T) {
	inv := store.Invoice{Label: "INV-KHZD-PF4B", Revision: 2, Client: store.InvoiceClient{Name: "  Priya  O'Neil-Natarajan "}}
	if got := PDFName("Brady Bangasser", inv); got != "Brady-Bangasser_INV-KHZD-PF4B-rev2_Priya-O-Neil-Natarajan" {
		t.Fatalf("got %q", got)
	}
	inv.Revision, inv.Client.Name = 1, "José Ñúñez"
	if got := PDFName("Brady Bangasser", inv); got != "Brady-Bangasser_INV-KHZD-PF4B_José-Ñúñez" || strings.Contains(got, " ") {
		t.Fatalf("got %q", got)
	}
}
