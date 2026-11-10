package admin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bbangasser/ledger/apps/api/internal/money"
	"github.com/bbangasser/ledger/apps/api/internal/store"
)

func (a *Admin) registerBilling(m *http.ServeMux) {
	m.Handle("GET /admin/clients", a.authed(a.listClients))
	m.Handle("POST /admin/clients", a.authed(a.createClient))
	m.Handle("GET /admin/clients/{client}", a.authed(a.showClient))
	m.Handle("POST /admin/clients/{client}", a.authed(a.updateClient))

	m.Handle("GET /admin/invoices", a.authed(a.listInvoices))
	m.Handle("GET /admin/invoices/new", a.authed(a.newInvoicePage))
	m.Handle("POST /admin/invoices", a.authed(a.createInvoice))
	m.Handle("GET /admin/invoices/{invoice}", a.authed(a.showInvoice))
	m.Handle("POST /admin/invoices/{invoice}/payments", a.authed(a.recordPayment))
	m.Handle("POST /admin/invoices/{invoice}/void", a.authed(a.voidInvoice))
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

// ---- clients ----

type clientForm struct {
	AppID       string
	ExternalRef string
	Name        string
	Email       string
}

func (f clientForm) input() store.ClientInput {
	in := store.ClientInput{Name: f.Name}
	if f.Email != "" {
		in.Email = &f.Email
	}
	return in
}

func parseClientForm(r *http.Request) clientForm {
	return clientForm{
		AppID:       r.PostFormValue("app"),
		ExternalRef: strings.TrimSpace(r.PostFormValue("external_ref")),
		Name:        strings.TrimSpace(r.PostFormValue("name")),
		Email:       strings.TrimSpace(r.PostFormValue("email")),
	}
}

type clientsView struct {
	base
	Clients   []store.Client
	HasMore   bool
	NextAfter string
	Apps      []store.AppSummary
	FilterApp string
	Query     string
	Form      clientForm
}

func (a *Admin) listClients(w http.ResponseWriter, r *http.Request) {
	a.renderClients(w, r, http.StatusOK, clientForm{AppID: r.URL.Query().Get("app")}, "")
}

func (a *Admin) renderClients(w http.ResponseWriter, r *http.Request, status int, form clientForm, errMsg string) {
	q := r.URL.Query()
	v := clientsView{base: a.base(r, "Clients"), FilterApp: q.Get("app"), Query: q.Get("q"), Form: form}
	var err error
	v.Clients, v.HasMore, err = a.store.ListClients(r.Context(), store.ClientFilter{
		AppID: v.FilterApp, Query: v.Query, StartingAfter: q.Get("after"), Limit: 50,
	})
	if err == nil {
		v.Apps, err = a.store.ListApps(r.Context())
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if v.HasMore {
		v.NextAfter = v.Clients[len(v.Clients)-1].ID
	}
	v.Error = errMsg
	a.render(w, status, "clients", v)
}

func (a *Admin) createClient(w http.ResponseWriter, r *http.Request) {
	form := parseClientForm(r)
	ref := form.ExternalRef
	if ref == "" {
		b := make([]byte, 5)
		_, _ = rand.Read(b)
		ref = "admin-" + hex.EncodeToString(b)
	}
	if _, err := a.store.GetApp(r.Context(), form.AppID); err != nil {
		a.renderClients(w, r, http.StatusUnprocessableEntity, form, "Pick an app.")
		return
	}
	if _, err := a.store.GetClientByRef(r.Context(), form.AppID, ref); err == nil {
		a.renderClients(w, r, http.StatusUnprocessableEntity, form, fmt.Sprintf("That app already has a client with ref %q.", ref))
		return
	}
	c, _, err := a.store.UpsertClient(r.Context(), form.AppID, ref, form.input())
	if msg, ok := inputMessage(err); ok {
		a.renderClients(w, r, http.StatusUnprocessableEntity, form, msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+c.ID, "client-created")
}

type clientView struct {
	base
	Client   store.Client
	Invoices []store.Invoice
	HasMore  bool
	Form     clientForm
}

func (a *Admin) loadClientView(r *http.Request) (clientView, error) {
	c, err := a.store.GetClient(r.Context(), "", r.PathValue("client"))
	if err != nil {
		return clientView{}, err
	}
	v := clientView{base: a.base(r, c.Name), Client: c, Form: clientForm{Name: c.Name}}
	if c.Email != nil {
		v.Form.Email = *c.Email
	}
	v.Invoices, v.HasMore, err = a.store.ListInvoices(r.Context(), store.InvoiceFilter{ClientID: c.ID, Limit: 100})
	return v, err
}

func (a *Admin) showClient(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadClientView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.render(w, http.StatusOK, "client", v)
}

func (a *Admin) updateClient(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadClientView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := parseClientForm(r)
	err = a.store.UpdateClient(r.Context(), v.Client.ID, form.input())
	if msg, ok := inputMessage(err); ok {
		v.Form, v.Error = form, msg
		a.render(w, http.StatusUnprocessableEntity, "client", v)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/clients/"+v.Client.ID, "saved")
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
	ClientID string
	Memo     string
	DueDate  string
	Lines    []lineForm
}

type clientGroup struct {
	App     string
	Clients []store.Client
}

type invoiceNewView struct {
	base
	Groups []clientGroup
	Form   invoiceForm
}

const formLines = 6

func (f *invoiceForm) pad() {
	for len(f.Lines) < formLines {
		f.Lines = append(f.Lines, lineForm{})
	}
}

func (a *Admin) renderNewInvoice(w http.ResponseWriter, r *http.Request, status int, form invoiceForm, errMsg string) {
	clients, err := a.store.AllClients(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var groups []clientGroup
	for _, c := range clients {
		if len(groups) == 0 || groups[len(groups)-1].App != c.AppName {
			groups = append(groups, clientGroup{App: c.AppName})
		}
		g := &groups[len(groups)-1]
		g.Clients = append(g.Clients, c)
	}
	form.pad()
	v := invoiceNewView{base: a.base(r, "New invoice"), Groups: groups, Form: form}
	v.Error = errMsg
	a.render(w, status, "invoice_new", v)
}

func (a *Admin) newInvoicePage(w http.ResponseWriter, r *http.Request) {
	a.renderNewInvoice(w, r, http.StatusOK, invoiceForm{ClientID: r.URL.Query().Get("client")}, "")
}

func (a *Admin) createInvoice(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := invoiceForm{
		ClientID: r.PostForm.Get("client"),
		Memo:     r.PostForm.Get("memo"),
		DueDate:  r.PostForm.Get("due_date"),
	}
	descs, qtys, prices := r.PostForm["line_description"], r.PostForm["line_quantity"], r.PostForm["line_price"]
	for i := range descs {
		form.Lines = append(form.Lines, lineForm{descs[i], at(qtys, i), at(prices, i)})
	}
	fail := func(msg string) { a.renderNewInvoice(w, r, http.StatusUnprocessableEntity, form, msg) }

	client, err := a.store.GetClient(r.Context(), "", form.ClientID)
	if err != nil {
		fail("Pick a client.")
		return
	}
	in := store.InvoiceInput{ClientID: client.ID, Memo: &form.Memo, DueDate: &form.DueDate}
	for n, l := range form.Lines {
		desc, qty, price := strings.TrimSpace(l.Description), strings.TrimSpace(l.Quantity), strings.TrimSpace(l.Price)
		if desc == "" && price == "" {
			continue // blank row
		}
		line := store.LineInput{Description: desc, Quantity: 1}
		if qty != "" {
			if _, err := fmt.Sscan(qty, &line.Quantity); err != nil {
				fail(fmt.Sprintf("Line %d: quantity must be a whole number.", n+1))
				return
			}
		}
		if line.UnitAmountCents, err = money.ParseDollars(price); err != nil {
			fail(fmt.Sprintf("Line %d: enter a price like 12.50.", n+1))
			return
		}
		in.Lines = append(in.Lines, line)
	}

	inv, _, err := a.store.CreateInvoice(r.Context(), client.AppID, in)
	if msg, ok := inputMessage(err); ok {
		fail(msg)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	redirect(w, r, "/admin/invoices/"+inv.ID, "invoice-created")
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
	Invoice store.Invoice
	PayURL  string
	PayForm paymentForm
}

func (a *Admin) loadInvoiceView(r *http.Request) (invoiceView, error) {
	inv, err := a.store.GetInvoice(r.Context(), "", r.PathValue("invoice"))
	if err != nil {
		return invoiceView{}, err
	}
	return invoiceView{
		base:    a.base(r, inv.Label()),
		Invoice: inv,
		PayURL:  a.publicURL + "/pay/" + inv.PayToken,
		PayForm: paymentForm{Method: "venmo", Amount: money.Input(inv.AmountDueCents)},
	}, nil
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
		v.PayForm, v.Error = form, msg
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
