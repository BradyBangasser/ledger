package admin

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

type harness struct {
	t   *testing.T
	srv *httptest.Server
	c   *http.Client
}

func newHarness(t *testing.T, st *store.Store, opts ...func(*Config, *http.ServeMux)) *harness {
	cfg := Config{Password: "pw", SessionKey: []byte("k"), BusinessName: "Test", PublicURL: "https://ledger.test",
		Files: files.Disk{Dir: t.TempDir()}}
	extra := http.NewServeMux()
	for _, o := range opts {
		o(&cfg, extra)
	}
	adm, err := New(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	adm.Register(mux)
	mux.Handle("/", extra)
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

func (h *harness) upload(path, field, filename string, data []byte) (int, string, string) {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile(field, filename)
	fw.Write(data)
	mw.Close()
	return h.do(h.c.Post(h.srv.URL+path, mw.FormDataContentType(), &buf))
}

func (h *harness) uploadForm(path string, fields map[string]string, field, filename string, data []byte) (int, string, string) {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile(field, filename)
	fw.Write(data)
	mw.Close()
	return h.do(h.c.Post(h.srv.URL+path, mw.FormDataContentType(), &buf))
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
	if !strings.Contains(body, `name="bill_to" value="existing"`) || !strings.Contains(body, `data-picked-name>Sam Smith<`) ||
		!strings.Contains(body, `"name":"Sam Smith"`) || !strings.Contains(body, `"app":"boozasser"`) {
		t.Fatal("new invoice page should preselect the client and include the searchable client list")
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
	if !strings.Contains(body, `badge badge-paid`) || strings.Contains(body, "Record a payment") {
		t.Fatal("invoice should be paid")
	}

	// Void a second invoice.
	_, path, _ = h.post("/admin/invoices", url.Values{"client": {clientID}, "line_description": {"Fee"}, "line_price": {"10"}})
	if _, _, body := h.post(path+"/void", nil); !strings.Contains(body, "Invoice voided") || !strings.Contains(body, "badge badge-void") {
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
	status, _, body = h.get("/admin/clients/" + clientID)
	if status != 200 || strings.Count(body, `<a class="primary nowrap" href="/admin/invoices/`) != 2 {
		t.Fatalf("client page: %d", status)
	}
	// One paid and one voided invoice: both show the date they closed.
	today := time.Now().UTC().Format("Jan 2, 2006")
	if strings.Count(body, `<div class="secondary nowrap">`+today+`</div>`) != 2 {
		t.Fatal("client page should show when invoices were paid or voided")
	}
}

func TestWebhookPages(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	hook := "https://booz.example/hook"
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "boozasser", WebhookURL: &hook})
	bare, _ := st.CreateApp(ctx, store.AppInput{Name: "bare"})
	h := newHarness(t, st)

	status, path, body := h.post("/admin/apps/"+app.ID+"/webhook-test", nil)
	if status != 200 || path != "/admin/webhooks" || !strings.Contains(body, "Test event queued") || !strings.Contains(body, ">ping<") {
		t.Fatalf("send test: %d %s", status, path)
	}
	if status, _, body := h.post("/admin/apps/"+bare.ID+"/webhook-test", nil); status != 409 || !strings.Contains(body, "no webhook URL") {
		t.Fatalf("test without URL: %d", status)
	}

	list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{})
	d := list[0]
	_ = st.MarkAttemptFailed(ctx, d.ID, "HTTP 500: boom", nil)

	_, _, body = h.get("/admin/apps")
	if !strings.Contains(body, "1 failed webhook<") {
		t.Fatal("apps list should flag failed webhooks")
	}
	_, _, body = h.get("/admin/webhooks/" + d.ID)
	for _, want := range []string{"badge badge-failed", "HTTP 500: boom", `&#34;type&#34;: &#34;ping&#34;`, "Retry now"} {
		if !strings.Contains(body, want) {
			t.Fatalf("delivery page missing %q", want)
		}
	}
	if _, _, body := h.post("/admin/webhooks/"+d.ID+"/retry", nil); !strings.Contains(body, "Queued") || !strings.Contains(body, "badge badge-pending") {
		t.Fatal("retry")
	}
	if _, _, body := h.get("/admin/webhooks?status=failed"); !strings.Contains(body, "No webhook deliveries match") {
		t.Fatal("status filter")
	}
}

func TestDirectInvoices(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	h := newHarness(t, st)

	// With no client chosen, the page opens on the search box (typing a name offers "New client").
	_, _, body := h.get("/admin/invoices/new")
	if !strings.Contains(body, `name="bill_to" value=""`) || !strings.Contains(body, `data-query`) {
		t.Fatal("bill-to should start on the client search")
	}

	// Validation errors don't leave a stray client behind.
	if status, _, body := h.post("/admin/invoices", url.Values{"bill_to": {"new"}, "name": {"Pat"}, "email": {"pat@example.com"}}); status != 422 || !strings.Contains(body, "Add at least one line") {
		t.Fatalf("no lines: %d", status)
	}
	if list, _, _ := st.ListClients(ctx, store.ClientFilter{}); len(list) != 0 {
		t.Fatal("client created despite invalid invoice")
	}

	newInvoice := func(name, email string) (string, string) {
		t.Helper()
		status, path, body := h.post("/admin/invoices", url.Values{
			"bill_to": {"new"}, "name": {name}, "email": {email},
			"line_description": {"Design work", ""}, "line_quantity": {"3", ""}, "line_price": {"150", ""},
		})
		if status != 200 || !strings.Contains(body, "Invoice created") {
			t.Fatalf("create direct invoice: %d", status)
		}
		return path, body
	}
	path, body := newInvoice("Pat Lee", "pat@example.com")
	for _, want := range []string{"$450.00", "Direct", "mailto:pat@example.com?", "Hi%20Pat%2C"} {
		if !strings.Contains(body, want) {
			i := strings.Index(body, "mailto:")
			t.Fatalf("invoice page missing %q (mailto: %.200s)", want, body[max(i, 0):])
		}
	}
	// Billing the same email again reuses the client.
	newInvoice("Pat L.", "PAT@example.com")
	clients, _, _ := st.ListClients(ctx, store.ClientFilter{AppID: store.DirectApp})
	if len(clients) != 1 || clients[0].BalanceCents != 90000 {
		t.Fatalf("direct clients: %+v", clients)
	}
	// No email means a new client each time.
	newInvoice("Walk-in", "")
	if clients, _, _ = st.ListClients(ctx, store.ClientFilter{AppID: store.DirectApp}); len(clients) != 2 {
		t.Fatalf("clients without email: %d", len(clients))
	}

	// Paying a direct invoice works and queues no webhooks (there's no app to notify).
	h.post(path+"/payments", url.Values{"method": {"cash"}, "amount": {"450"}})
	inv, _ := st.GetInvoice(ctx, "", strings.TrimPrefix(path, "/admin/invoices/"))
	if inv.Status != store.InvoicePaid || inv.AppID != "" {
		t.Fatalf("direct invoice after payment: %+v", inv)
	}
	if list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{}); len(list) != 0 {
		t.Fatal("direct invoices must not queue webhooks")
	}

	// Filters and overview.
	if _, _, body := h.get("/admin/invoices?app=direct&status=open"); strings.Count(body, `">INV-`) != 2 {
		t.Fatal("direct + open filter")
	}
	_, _, body = h.get("/admin/")
	for _, want := range []string{"$900.00", "2 open invoices", "$450.00", "Recent payments"} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview missing %q", want)
		}
	}

	// Creating a direct client from the clients page.
	if status, path, _ := h.post("/admin/clients", url.Values{"name": {"Robin"}, "email": {"robin@example.com"}}); status != 200 || !strings.HasPrefix(path, "/admin/clients/") {
		t.Fatalf("create direct client: %d %s", status, path)
	}
	// A business can be billed as a new client, with a phone number.
	_, bizPath, _ := h.post("/admin/invoices", url.Values{"bill_to": {"new"}, "kind": {"business"}, "name": {"Acme Co"}, "phone": {"555-0111"},
		"line_description": {"Consulting"}, "line_price": {"100"}})
	biz, _ := st.GetInvoice(ctx, "", strings.TrimPrefix(bizPath, "/admin/invoices/"))
	if c, _ := st.GetClient(ctx, "", biz.Client.ID); !c.IsBusiness() || c.Phone == nil || *c.Phone != "555-0111" {
		t.Fatalf("new business client: %+v", c)
	}
	// Static assets are served with a version for cache-busting.
	if !strings.Contains(body, "/static/admin.css?v=") {
		t.Fatal("admin.css should be versioned")
	}
}

func TestProfilesFilesAndLogo(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	h := newHarness(t, st)

	_, path, _ := h.post("/admin/clients", url.Values{"kind": {"person"}, "name": {"Jordan Alvarez"}, "email": {"jordan@example.com"}, "phone": {"555-0199"}})
	_, bizPath, _ := h.post("/admin/clients", url.Values{"kind": {"business"}, "name": {"Acme Brewing"}})
	jordan := strings.TrimPrefix(path, "/admin/clients/")
	acme := strings.TrimPrefix(bizPath, "/admin/clients/")

	// Profile edit, including validation re-opening the dialog.
	if status, _, body := h.post(path, url.Values{"kind": {"person"}, "name": {"Jordan Alvarez"}, "birthday": {"3000-01-01"}}); status != 422 || !strings.Contains(body, `id="edit-dialog" class="dialog-wide" aria-labelledby="edit-title" data-open`) {
		t.Fatalf("bad birthday: %d", status)
	}
	_, _, body := h.post(path, url.Values{"kind": {"person"}, "name": {"Jordan Alvarez"}, "email": {"jordan@example.com"}, "phone": {"555-0199"},
		"birthday": {"1990-04-21"}, "address": {"12 Hop Lane"}, "notes": {"Brews a great saison.\nAllergic to cats."}})
	for _, want := range []string{"Client updated", "555-0199", "Apr 21, 1990", "12 Hop Lane", "Allergic to cats.", ">JA<"} {
		if !strings.Contains(body, want) {
			t.Fatalf("profile page missing %q", want)
		}
	}

	// Relationship shows on both sides with the right labels.
	h.post(path+"/relations", url.Values{"related": {acme}, "label": {"Employer"}, "reverse": {"Employee"}})
	if _, _, body := h.get(path); !strings.Contains(body, "Acme Brewing") || !strings.Contains(body, `<div class="secondary">Employer</div>`) {
		t.Fatal("relation missing on Jordan's page")
	}
	if _, _, body := h.get(bizPath); !strings.Contains(body, "Jordan Alvarez") || !strings.Contains(body, `<div class="secondary">Employee</div>`) {
		t.Fatal("relation missing on Acme's page")
	}

	// File upload, inline view, forced download, delete.
	status, _, body := h.upload(path+"/files", "files", "w9 form.pdf", []byte("%PDF-1.4 fake"))
	if status != 200 || !strings.Contains(body, "w9 form.pdf") {
		t.Fatalf("upload: %d", status)
	}
	list, _ := st.ListFiles(ctx, jordan)
	if len(list) != 1 || list[0].ContentType != "application/pdf" {
		t.Fatalf("files: %+v", list)
	}
	fileURL := path + "/files/" + list[0].ID
	resp, err := h.c.Get(h.srv.URL + fileURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Content-Disposition") != `inline; filename="w9 form.pdf"` || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("file headers: %v", resp.Header)
	}
	// HTML uploads are never rendered inline.
	h.upload(path+"/files", "files", "evil.html", []byte("<html><script>alert(1)</script></html>"))
	list, _ = st.ListFiles(ctx, jordan)
	resp, _ = h.c.Get(h.srv.URL + path + "/files/" + list[0].ID)
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("html file should download: %v", resp.Header)
	}
	h.post(fileURL+"/delete", nil)
	if list, _ = st.ListFiles(ctx, jordan); len(list) != 1 {
		t.Fatalf("after delete: %d files", len(list))
	}
	if status, _, _ := h.get(fileURL); status != 404 {
		t.Fatalf("deleted file: %d", status)
	}

	// Business profiles: create one with a logo; non-images are rejected.
	if status, _, body := h.uploadForm("/admin/settings/brands", map[string]string{"name": "Club"}, "logo", "logo.txt", []byte("hello")); status != 422 || !strings.Contains(body, "Use a PNG") {
		t.Fatalf("bad logo: %d", status)
	}
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	_, _, body = h.uploadForm("/admin/settings/brands", map[string]string{"name": "Brew Club", "email": "club@example.com"}, "logo", "logo.png", png)
	if !strings.Contains(body, "Profile saved") || !strings.Contains(body, "Brew Club") || !strings.Contains(body, "/branding/") {
		t.Fatal("profile with logo")
	}
	brands, _ := st.ListBrands(ctx)
	if len(brands) != 1 || !brands[0].IsDefault || brands[0].LogoType != "image/png" {
		t.Fatalf("brands: %+v", brands)
	}
}

func TestEditAndCreditPages(t *testing.T) {
	st := store.New(testdb.New(t))
	h := newHarness(t, st)
	_, path, _ := h.post("/admin/invoices", url.Values{"bill_to": {"new"}, "name": {"Pat"},
		"line_description": {"Hours"}, "line_quantity": {"10"}, "line_price": {"80"}})

	_, _, body := h.get(path + "/edit")
	if !strings.Contains(body, "Edit INV-") || !strings.Contains(body, `value="80.00"`) || !strings.Contains(body, "Save changes") {
		t.Fatal("edit page should be prefilled")
	}
	_, _, body = h.post(path+"/edit", url.Values{"memo": {"Revised estimate"}, "due_date": {"2027-02-01"},
		"line_description": {"Hours", "Materials"}, "line_quantity": {"8", "1"}, "line_price": {"80", "45.50"}})
	for _, want := range []string{"Invoice updated", "$685.50", "Materials", "Revised estimate"} {
		if !strings.Contains(body, want) {
			t.Fatalf("after edit missing %q", want)
		}
	}

	h.post(path+"/payments", url.Values{"method": {"cash"}, "amount": {"600"}})
	if status, _, body := h.post(path+"/credit", url.Values{"amount": {"100"}}); status != 422 || !strings.Contains(body, "more than the $85.50 still due") {
		t.Fatalf("over-credit: %d", status)
	}
	_, _, body = h.post(path+"/credit", url.Values{"amount": {"85.50"}, "reason": {"Rounding courtesy"}})
	for _, want := range []string{"Credit applied", "badge badge-paid", "Rounding courtesy", "<span>Credit</span><span>−$85.50</span>", "<span>Paid</span><span>−$600.00</span>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("after credit missing %q", want)
		}
	}
	if strings.Contains(body, `href="`+path+`/edit"`) {
		t.Fatal("paid invoices shouldn't offer Edit")
	}
}
