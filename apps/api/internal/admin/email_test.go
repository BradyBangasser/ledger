package admin

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/mail"
	"github.com/bbangasser/ledger/apps/api/internal/pay"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

type fakeMailer struct {
	mu   sync.Mutex
	sent []mail.Message
	fail error
}

func (f *fakeMailer) Send(_ context.Context, m mail.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.sent = append(f.sent, m)
	return nil
}

func TestSendInvoiceEmailAndTracking(t *testing.T) {
	st := store.New(testdb.New(t))
	st.PublicURL = "https://ledger.test"
	ctx := t.Context()
	if _, _, err := st.EnsureDefaultBrand(ctx, "Brady Bangasser", "brady@bangasser.dev"); err != nil {
		t.Fatal(err)
	}
	mailer := &fakeMailer{}
	h := newHarness(t, st, func(c *Config, extra *http.ServeMux) {
		c.Mailer, c.MailFrom = mailer, "invoices@bangasser.dev"
		p, err := pay.New(st, pay.Config{BusinessName: "Brady Bangasser", PublicURL: "https://ledger.test"})
		if err != nil {
			t.Fatal(err)
		}
		p.Register(extra)
	})

	_, path, body := h.post("/admin/invoices", url.Values{"bill_to": {"new"}, "name": {"Pat Lee"}, "email": {"pat@example.com"},
		"line_description": {"Design"}, "line_price": {"300"}, "due_date": {"2027-01-15"}})
	if !strings.Contains(body, `id="email-dialog"`) || !strings.Contains(body, `value="Invoice INV-`) || !strings.Contains(body, "Hi Pat,") ||
		!strings.Contains(body, "Not viewed yet") {
		t.Fatal("email dialog should be prefilled")
	}
	inv, _ := st.GetInvoice(ctx, "", strings.TrimPrefix(path, "/admin/invoices/"))

	if status, _, body := h.post(path+"/email", url.Values{"to": {"not an email"}, "subject": {"x"}, "message": {"x"}}); status != 422 || !strings.Contains(body, "a valid email address") {
		t.Fatalf("bad address: %d", status)
	}
	_, _, body = h.post(path+"/email", url.Values{"to": {"pat@example.com"}, "subject": {"Your invoice"}, "message": {"Hi Pat,\n\nHere it is.\n\nThanks"}})
	if !strings.Contains(body, "Email sent") || !strings.Contains(body, "Your invoice") || !strings.Contains(body, ">Sent</span>") {
		t.Fatal("after send")
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("sent %d", len(mailer.sent))
	}
	m := mailer.sent[0]
	emails, _ := st.ListInvoiceEmails(ctx, inv.ID)
	id := emails[0].ID
	if m.FromName != "Brady Bangasser" || m.From != "invoices@bangasser.dev" || m.ReplyTo != "brady@bangasser.dev" || m.To != "pat@example.com" ||
		!strings.Contains(m.HTML, inv.PayURL+"?m="+id) || !strings.Contains(m.HTML, "https://ledger.test/e/"+id+"/open.gif") ||
		!strings.Contains(m.HTML, "$300.00") || !strings.Contains(m.Text, inv.PayURL+"?m="+id) || !strings.Contains(m.HTML, `<p style="margin:0 0 14px;white-space:pre-line;">Here it is.</p>`) {
		t.Fatalf("message: %+v", m)
	}

	// Opening the email (tracking image) and clicking through are recorded once each.
	for range 2 {
		resp, err := h.c.Get(h.srv.URL + "/e/" + id + "/open.gif")
		if err != nil || resp.Header.Get("Content-Type") != "image/gif" {
			t.Fatalf("pixel: %v %v", err, resp.Header)
		}
		resp.Body.Close()
	}
	h.get(strings.TrimPrefix(inv.PayURL, "https://ledger.test") + "?m=" + id)
	h.get(strings.TrimPrefix(inv.PayURL, "https://ledger.test") + "?m=" + id)
	emails, _ = st.ListInvoiceEmails(ctx, inv.ID)
	if emails[0].OpenCount != 2 || emails[0].ClickCount != 2 || emails[0].FirstClickedAt == nil {
		t.Fatalf("tracking: %+v", emails[0])
	}
	_, _, body = h.get(path)
	for _, want := range []string{">Clicked</span>", "Viewed 1×", "latest clicked", "Emailed " + inv.Label + " to pat@example.com",
		"Opened the invoice email sent to pat@example.com", "Opened the invoice from the email sent to pat@example.com", "Viewed " + inv.Label} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice page missing %q", want)
		}
	}
	events, _, _ := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv.ID})
	counts := map[string]int{}
	for _, e := range events {
		counts[e.Action]++
	}
	if counts["email.sent"] != 1 || counts["email.opened"] != 1 || counts["email.clicked"] != 1 || counts["invoice.viewed"] != 1 {
		t.Fatalf("events: %v", counts)
	}

	// A failed send is shown and logged.
	mailer.fail = context.DeadlineExceeded
	if status, _, body := h.post(path+"/email", url.Values{"to": {"pat@example.com"}, "subject": {"Again"}, "message": {"x"}}); status != 422 || !strings.Contains(body, "Couldn&#39;t send the email") {
		t.Fatalf("failed send: %d", status)
	}
	if _, _, body := h.get(path); !strings.Contains(body, ">Failed</span>") {
		t.Fatal("failed email should be listed")
	}

	// Unknown tracking ids are harmless.
	resp, _ := h.c.Get(h.srv.URL + "/e/00000000-0000-0000-0000-000000000000/open.gif")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("unknown pixel: %d", resp.StatusCode)
	}
}

func TestEmailOffShowsMailto(t *testing.T) {
	st := store.New(testdb.New(t))
	h := newHarness(t, st)
	_, _, body := h.post("/admin/invoices", url.Values{"bill_to": {"new"}, "name": {"Pat"}, "email": {"pat@example.com"},
		"line_description": {"x"}, "line_price": {"1"}})
	if strings.Contains(body, `id="email-dialog"`) || !strings.Contains(body, "mailto:pat@example.com") {
		t.Fatal("without SMTP the page should fall back to a mailto link")
	}
}

func TestAppProfilePicker(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	st.EnsureDefaultBrand(ctx, "Brady Bangasser", "")
	club, _ := st.CreateBrand(ctx, store.BrandInput{Name: "Brew Club"})
	h := newHarness(t, st)

	_, _, body := h.get("/admin/apps")
	if !strings.Contains(body, `The default profile (Brady Bangasser)`) || !strings.Contains(body, `<option value="`+club.ID+`">Brew Club</option>`) {
		t.Fatal("new app dialog should offer profiles")
	}
	_, path, body := h.post("/admin/apps", url.Values{"name": {"booz"}, "brand": {club.ID}})
	if !strings.Contains(body, "Invoices from <a") || !strings.Contains(body, ">Brew Club</a>") {
		t.Fatalf("app header should show its profile (%s)", path)
	}
	if _, _, body := h.get("/admin/apps"); !strings.Contains(body, "<td>Brew Club</td>") {
		t.Fatal("apps list should show the profile")
	}
	if status, _, body := h.post("/admin/apps", url.Values{"name": {"bad"}, "brand": {"00000000-0000-0000-0000-000000000000"}}); status != 422 || !strings.Contains(body, "No business profile") {
		t.Fatalf("unknown profile: %d", status)
	}
	app, _ := st.GetApp(ctx, strings.TrimPrefix(path, "/admin/apps/"))
	if app.BrandID != club.ID {
		t.Fatalf("app brand: %q", app.BrandID)
	}
}
