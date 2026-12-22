package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/money"
	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerBilling(m *http.ServeMux) {
	a.registerClients(m)

	m.Handle("GET /admin/invoices", a.authed(a.listInvoices))
	m.Handle("GET /admin/invoices/new", a.authed(a.newInvoicePage))
	m.Handle("POST /admin/invoices", a.authed(a.createInvoice))
	m.Handle("GET /admin/invoices/{invoice}", a.authed(a.showInvoice))
	m.Handle("POST /admin/invoices/{invoice}/payments", a.authed(a.recordPayment))
	m.Handle("POST /admin/invoices/{invoice}/void", a.authed(a.voidInvoice))
	m.Handle("POST /admin/invoices/{invoice}/credit", a.authed(a.applyCredit))
	m.Handle("POST /admin/invoices/{invoice}/email", a.authed(a.sendInvoiceEmail))
	m.Handle("GET /admin/invoices/{invoice}/edit", a.authed(a.editInvoicePage))
	m.Handle("POST /admin/invoices/{invoice}/edit", a.authed(a.updateInvoice))
}

func inputMessage(err error) (string, bool) {
	var ie *store.InputError
	var se *store.StateError
	switch {
	case errors.As(err, &ie):
		return capitalize(ie.Message) + ".", true
	case errors.As(err, &se):
		return capitalize(se.Message) + ".", true
	}
	return "", false
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ---- overview ----

type overviewView struct {
	base
	Stats     store.Overview
	Invoices  []store.Invoice
	Payments  []store.RecentPayment
	Birthdays []store.Client
}

func (a *Admin) overview(w http.ResponseWriter, r *http.Request) {
	v := overviewView{base: a.base(r, "Overview")}
	var err error
	if v.Stats, err = a.store.Overview(r.Context()); err == nil {
		if v.Invoices, _, err = a.store.ListInvoices(r.Context(), store.InvoiceFilter{Limit: 8}); err == nil {
			if v.Payments, err = a.store.RecentPayments(r.Context(), 6); err == nil {
				v.Birthdays, err = a.store.UpcomingBirthdays(r.Context(), 14)
			}
		}
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, http.StatusOK, "overview", v)
}

// ---- invoices ----

type invoicesView struct {
	base
	Invoices     []store.Invoice
	HasMore      bool
	NextAfter    string
	Apps         []store.AppSummary
	FilterApp    string
	FilterStatus string
}

// StatusURL links to this list with a different status filter, keeping the source filter.
func (v invoicesView) StatusURL(status string) string {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if v.FilterApp != "" {
		q.Set("app", v.FilterApp)
	}
	if len(q) == 0 {
		return "/admin/invoices"
	}
	return "/admin/invoices?" + q.Encode()
}

func (a *Admin) listInvoices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := invoicesView{base: a.base(r, "Invoices"), FilterApp: q.Get("app"), FilterStatus: q.Get("status")}
	var err error
	v.Invoices, v.HasMore, err = a.store.ListInvoices(r.Context(), store.InvoiceFilter{
		AppID: v.FilterApp, Status: v.FilterStatus, StartingAfter: q.Get("after"), Limit: 50,
	})
	if msg, ok := inputMessage(err); ok {
		v.Error, err = msg, nil
	}
	if err == nil {
		v.Apps, err = a.store.ListApps(r.Context())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if v.HasMore {
		v.NextAfter = v.Invoices[len(v.Invoices)-1].ID
	}
	a.render(w, http.StatusOK, "invoices", v)
}

type lineForm struct{ Description, Quantity, Price string }

type invoiceForm struct {
	BrandID  string // "" = automatic (the app's profile, else the default)
	BillTo   string // "existing", "new", or "" (not chosen yet)
	ClientID string
	Kind     string // for a new client: person | business
	Name     string
	Email    string
	Phone    string
	Memo     string
	DueDate  string
	Lines    []lineForm
}

type clientGroup struct {
	App     string
	Clients []store.Client
}

// clientOption is a client as the "Bill to" picker searches it.
type clientOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
	Kind  string `json:"kind"`
	App   string `json:"app"`
}

type invoiceNewView struct {
	base
	Brands  []store.Brand
	Clients []clientOption
	Picked  *clientOption // preselected client, if any
	Groups  []clientGroup
	Form    invoiceForm
	Blank   lineForm       // template row for the line editor
	Editing *store.Invoice // set when editing an existing invoice
}

func (a *Admin) renderNewInvoice(w http.ResponseWriter, r *http.Request, status int, form invoiceForm, errMsg string) {
	clients, err := a.store.AllClients(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var groups []clientGroup
	for _, c := range clients {
		name := c.AppName
		if c.AppID == "" {
			name = "Direct"
		}
		if len(groups) == 0 || groups[len(groups)-1].App != name {
			groups = append(groups, clientGroup{App: name})
		}
		g := &groups[len(groups)-1]
		g.Clients = append(g.Clients, c)
	}
	v := invoiceNewView{base: a.base(r, "New invoice"), Groups: groups, Brands: a.brandOptions(r)}
	for _, c := range clients {
		o := clientOption{ID: c.ID, Name: c.Name, Kind: c.Kind, App: c.AppName}
		if c.Email != nil {
			o.Email = *c.Email
		}
		if c.Phone != nil {
			o.Phone = *c.Phone
		}
		if o.App == "" {
			o.App = "Direct"
		}
		v.Clients = append(v.Clients, o)
		if c.ID == form.ClientID {
			v.Picked = &v.Clients[len(v.Clients)-1]
		}
	}
	switch {
	case form.BillTo == "new":
	case v.Picked != nil:
		form.BillTo = "existing"
	default:
		form.BillTo = ""
	}
	if form.Kind == "" {
		form.Kind = "person"
	}
	if len(form.Lines) == 0 {
		form.Lines = []lineForm{{}}
	}
	v.Form = form
	v.Error = errMsg
	a.render(w, status, "invoice_new", v)
}

func (a *Admin) newInvoicePage(w http.ResponseWriter, r *http.Request) {
	a.renderNewInvoice(w, r, http.StatusOK, invoiceForm{ClientID: r.URL.Query().Get("client")}, "")
}

func (a *Admin) createInvoice(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := invoiceForm{
		BrandID:  r.PostForm.Get("brand"),
		BillTo:   r.PostForm.Get("bill_to"),
		ClientID: r.PostForm.Get("client"),
		Kind:     r.PostForm.Get("kind"),
		Name:     strings.TrimSpace(r.PostForm.Get("name")),
		Email:    strings.TrimSpace(r.PostForm.Get("email")),
		Phone:    strings.TrimSpace(r.PostForm.Get("phone")),
		Memo:     r.PostForm.Get("memo"),
		DueDate:  r.PostForm.Get("due_date"),
	}
	fail := func(msg string) { a.renderNewInvoice(w, r, http.StatusUnprocessableEntity, form, msg) }
	var lines []store.LineInput
	var msg string
	form.Lines, lines, msg = parseLines(r)
	// Validate lines before creating a new client, so a bad form doesn't leave one behind.
	if msg != "" {
		fail(msg)
		return
	}
	in := store.InvoiceInput{Memo: &form.Memo, DueDate: &form.DueDate, Lines: lines}

	var client store.Client
	var err error
	if form.ClientID == "" && form.BillTo != "new" {
		form.ClientID = r.PostForm.Get("client_nojs") // the picker's no-JavaScript fallback
	}
	if form.BillTo == "new" {
		client, err = a.store.FindOrCreateDirectClient(r.Context(), store.ClientInput{
			Name: form.Name, Email: optional(form.Email), Phone: optional(form.Phone), Kind: form.Kind})
	} else {
		client, err = a.store.GetClient(r.Context(), "", form.ClientID)
		if errors.Is(err, store.ErrNotFound) {
			fail("Choose who this invoice is for.")
			return
		}
	}
	if msg, ok := inputMessage(err); ok {
		fail(msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}

	in.ClientID, in.BrandID = client.ID, form.BrandID
	inv, _, err := a.store.CreateInvoice(r.Context(), client.AppID, in)
	if msg, ok := inputMessage(err); ok {
		if form.BillTo == "new" { // keep the client picked on retry
			form.BillTo, form.ClientID = "existing", client.ID
		}
		fail(msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+inv.ID, "invoice-created")
}

// parseLines reads the line editor. It returns the rows as typed (for re-rendering) and the
// parsed lines, or a message describing the first problem.
func parseLines(r *http.Request) ([]lineForm, []store.LineInput, string) {
	_ = r.ParseForm()
	var rows []lineForm
	descs, qtys, prices := r.PostForm["line_description"], r.PostForm["line_quantity"], r.PostForm["line_price"]
	for i := range descs {
		l := lineForm{descs[i], at(qtys, i), at(prices, i)}
		if strings.TrimSpace(l.Description+l.Quantity+l.Price) != "" {
			rows = append(rows, l)
		}
	}
	var lines []store.LineInput
	for n, l := range rows {
		line := store.LineInput{Description: strings.TrimSpace(l.Description), Quantity: 1}
		if q := strings.TrimSpace(l.Quantity); q != "" {
			n64, err := strconv.ParseInt(q, 10, 64)
			if err != nil {
				return rows, nil, fmt.Sprintf("Line %d: quantity must be a whole number.", n+1)
			}
			line.Quantity = n64
		}
		cents, err := money.ParseDollars(l.Price)
		if err != nil {
			return rows, nil, fmt.Sprintf("Line %d: enter a price like 12.50.", n+1)
		}
		line.UnitAmountCents = cents
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return rows, nil, "Add at least one line item."
	}
	return rows, lines, ""
}

func at(s []string, i int) string {
	if i < len(s) {
		return s[i]
	}
	return ""
}

type paymentForm struct{ Method, Amount, Note string }

type invoiceView struct {
	base
	Events       []store.Event
	MoreEvents   bool
	Emails       []store.InvoiceEmail
	EmailEnabled bool
	EmailForm    emailForm
	EmailDialog  bool
	Views        int
	LastViewed   *time.Time
	Invoice      store.Invoice
	Overdue      bool
	PayURL       string
	MailtoURL    string
	PayForm      paymentForm
	PayDialog    bool
	CreditForm   paymentForm
	CreditDialog bool
}

func (a *Admin) loadInvoiceView(r *http.Request) (invoiceView, error) {
	inv, err := a.getInvoice(r)
	if err != nil {
		return invoiceView{}, err
	}
	v := invoiceView{
		base:       a.base(r, inv.Label),
		Invoice:    inv,
		Overdue:    inv.Overdue(a.now()),
		PayURL:     a.publicURL + "/pay/" + inv.PayToken,
		PayForm:    paymentForm{Method: "venmo", Amount: money.Input(inv.AmountDueCents)},
		CreditForm: paymentForm{Method: "credit", Amount: money.Input(inv.AmountDueCents)},
	}
	if v.Events, v.MoreEvents, err = a.store.ListEvents(r.Context(), store.EventFilter{InvoiceID: inv.ID, Limit: 50}); err != nil {
		return v, err
	}
	if v.Emails, err = a.store.ListInvoiceEmails(r.Context(), inv.ID); err != nil {
		return v, err
	}
	if v.Views, v.LastViewed, err = a.store.InvoiceViews(r.Context(), inv.ID); err != nil {
		return v, err
	}
	v.EmailEnabled = a.mailer != nil
	v.EmailForm = defaultEmail(inv)
	if inv.Client.Email != nil && inv.Status == store.InvoiceOpen {
		v.MailtoURL = mailto(*inv.Client.Email, inv, inv.Brand.Name, v.PayURL)
	}
	return v, nil
}

// mailto builds a link that opens the admin's mail client with the invoice ready to send.
func mailto(to string, inv store.Invoice, from, payURL string) string {
	first := strings.Fields(inv.Client.Name)
	greeting := "Hi,"
	if len(first) > 0 {
		greeting = "Hi " + first[0] + ","
	}
	due := ""
	if inv.DueDate != nil {
		due = " It's due " + *inv.DueDate + "."
	}
	body := fmt.Sprintf("%s\n\nHere's invoice %s for %s.%s\n\nYou can view and pay it here:\n%s\n\nThanks,\n%s",
		greeting, inv.Label, money.Format(inv.AmountDueCents), due, payURL, from)
	q := url.Values{"subject": {fmt.Sprintf("Invoice %s from %s", inv.Label, from)}, "body": {body}}
	return "mailto:" + url.PathEscape(to) + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

func (a *Admin) showInvoice(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadInvoiceView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, http.StatusOK, "invoice", v)
}

func (a *Admin) recordPayment(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadInvoiceView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := paymentForm{r.PostFormValue("method"), r.PostFormValue("amount"), r.PostFormValue("note")}
	cents, err := money.ParseDollars(form.Amount)
	if err != nil {
		err = &store.InputError{Field: "amount", Message: "enter an amount like 12.50"}
	} else {
		_, _, err = a.store.RecordPayment(r.Context(), "", v.Invoice.ID, store.PaymentInput{Method: form.Method, AmountCents: cents, Note: &form.Note})
	}
	if msg, ok := inputMessage(err); ok {
		v.PayForm, v.Error, v.PayDialog = form, msg, true
		a.render(w, http.StatusUnprocessableEntity, "invoice", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+v.Invoice.ID, "payment-recorded")
}

func (a *Admin) voidInvoice(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadInvoiceView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	_, err = a.store.VoidInvoice(r.Context(), "", v.Invoice.ID)
	if msg, ok := inputMessage(err); ok {
		v.Error = msg
		a.render(w, http.StatusConflict, "invoice", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+v.Invoice.ID, "invoice-voided")
}

func (a *Admin) applyCredit(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadInvoiceView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := paymentForm{Method: "credit", Amount: r.PostFormValue("amount"), Note: r.PostFormValue("reason")}
	cents, err := money.ParseDollars(form.Amount)
	if err != nil {
		err = &store.InputError{Field: "amount", Message: "enter an amount like 12.50"}
	} else {
		_, err = a.store.ApplyCredit(r.Context(), v.Invoice.ID, cents, optional(form.Note))
	}
	if msg, ok := inputMessage(err); ok {
		v.CreditForm, v.Error, v.CreditDialog = form, msg, true
		a.render(w, http.StatusUnprocessableEntity, "invoice", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+v.Invoice.ID, "credit-applied")
}

func (a *Admin) editInvoicePage(w http.ResponseWriter, r *http.Request) {
	inv, err := a.store.GetInvoice(r.Context(), "", r.PathValue("invoice"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if inv.Status != store.InvoiceOpen {
		redirect(w, r, "/admin/invoices/"+inv.ID, "")
		return
	}
	form := invoiceForm{ClientID: inv.Client.ID, BrandID: inv.Brand.ID}
	if inv.Memo != nil {
		form.Memo = *inv.Memo
	}
	if inv.DueDate != nil {
		form.DueDate = *inv.DueDate
	}
	for _, l := range inv.Lines {
		form.Lines = append(form.Lines, lineForm{l.Description, strconv.FormatInt(l.Quantity, 10), money.Input(l.UnitAmountCents)})
	}
	a.renderEditInvoice(w, r, http.StatusOK, inv, form, "")
}

func (a *Admin) renderEditInvoice(w http.ResponseWriter, r *http.Request, status int, inv store.Invoice, form invoiceForm, errMsg string) {
	if len(form.Lines) == 0 {
		form.Lines = []lineForm{{}}
	}
	v := invoiceNewView{base: a.base(r, "Edit "+inv.Label), Form: form, Editing: &inv, Brands: a.brandOptions(r)}
	v.Error = errMsg
	a.render(w, status, "invoice_new", v)
}

func (a *Admin) updateInvoice(w http.ResponseWriter, r *http.Request) {
	inv, err := a.store.GetInvoice(r.Context(), "", r.PathValue("invoice"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := invoiceForm{ClientID: inv.Client.ID, Memo: r.PostFormValue("memo"), DueDate: r.PostFormValue("due_date"), BrandID: r.PostFormValue("brand")}
	var lines []store.LineInput
	var msg string
	if form.Lines, lines, msg = parseLines(r); msg != "" {
		a.renderEditInvoice(w, r, http.StatusUnprocessableEntity, inv, form, msg)
		return
	}
	edit := store.InvoiceEdit{Memo: &form.Memo, DueDate: &form.DueDate, Lines: lines, RefreshSender: r.PostFormValue("refresh_sender") != ""}
	if form.BrandID != "" {
		edit.BrandID = &form.BrandID
	}
	_, err = a.store.UpdateInvoice(r.Context(), "", inv.ID, edit)
	if msg, ok := inputMessage(err); ok {
		a.renderEditInvoice(w, r, http.StatusUnprocessableEntity, inv, form, msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+inv.ID, "invoice-saved")
}

// getInvoice loads the invoice in the path, filling in the configured business when no
// profile exists yet.
func (a *Admin) getInvoice(r *http.Request) (store.Invoice, error) {
	inv, err := a.store.GetInvoice(r.Context(), "", r.PathValue("invoice"))
	if err == nil && inv.Brand.Name == "" {
		inv.Brand.Name = a.businessName
		if a.businessEmail != "" {
			inv.Brand.Email = &a.businessEmail
		}
	}
	return inv, err
}
