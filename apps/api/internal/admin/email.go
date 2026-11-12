package admin

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"net/http"
	"net/mail"
	"strings"
	texttemplate "text/template"
	"time"

	ledgermail "github.com/bbangasser/ledger/apps/api/internal/mail"
	"github.com/bbangasser/ledger/apps/api/internal/money"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/ui"
)

//go:embed emails/*
var emailFS embed.FS

var (
	emailHTML = htmltemplate.Must(htmltemplate.New("invoice.html").Funcs(ui.Funcs()).ParseFS(emailFS, "emails/invoice.html"))
	emailText = texttemplate.Must(texttemplate.New("invoice.txt").Funcs(texttemplate.FuncMap(ui.Funcs())).ParseFS(emailFS, "emails/invoice.txt"))
)

type emailForm struct{ To, Subject, Message string }

// defaultEmail drafts the subject and message for an invoice.
func defaultEmail(inv store.Invoice) emailForm {
	f := emailForm{Subject: fmt.Sprintf("Invoice %s from %s", inv.Label, inv.Brand.Name)}
	if inv.Client.Email != nil {
		f.To = *inv.Client.Email
	}
	greeting := "Hi,"
	if first := strings.Fields(inv.Client.Name); len(first) > 0 {
		greeting = "Hi " + first[0] + ","
	}
	switch inv.Status {
	case store.InvoicePaid:
		f.Subject = fmt.Sprintf("Receipt for invoice %s from %s", inv.Label, inv.Brand.Name)
		f.Message = fmt.Sprintf("%s\n\nHere's a copy of invoice %s, paid in full. Thank you!\n\n%s", greeting, inv.Label, inv.Brand.Name)
	case store.InvoiceVoid:
		f.Message = fmt.Sprintf("%s\n\nInvoice %s has been canceled, so there's nothing to pay.\n\n%s", greeting, inv.Label, inv.Brand.Name)
	default:
		due := ""
		if inv.DueDate != nil {
			if d, err := time.Parse("2006-01-02", *inv.DueDate); err == nil {
				due = ", due " + d.Format("January 2")
			}
		}
		f.Message = fmt.Sprintf("%s\n\nHere's invoice %s for %s%s. You can view it and pay by card or Venmo using the link below.\n\nThanks,\n%s",
			greeting, inv.Label, money.Format(inv.AmountDueCents), due, inv.Brand.Name)
	}
	return f
}

type emailData struct {
	Invoice    store.Invoice
	Paragraphs []string
	Message    string
	LinkURL    string
	PixelURL   string
	Button     string
}

func (a *Admin) sendInvoiceEmail(w http.ResponseWriter, r *http.Request) {
	v, err := a.loadInvoiceView(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	form := emailForm{
		To:      strings.TrimSpace(r.PostFormValue("to")),
		Subject: strings.TrimSpace(r.PostFormValue("subject")),
		Message: strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("message"), "\r\n", "\n")),
	}
	fail := func(msg string) {
		v.EmailForm, v.Error, v.EmailDialog = form, msg, true
		a.render(w, http.StatusUnprocessableEntity, "invoice", v)
	}
	switch {
	case a.mailer == nil:
		fail("Email isn't set up. Add SMTP_HOST and MAIL_FROM to the server's environment.")
		return
	case form.Subject == "" || len(form.Subject) > 200 || strings.ContainsAny(form.Subject, "\r\n"):
		fail("Enter a subject (up to 200 characters).")
		return
	case len(form.Message) > 5000:
		fail("The message must be 5000 characters or fewer.")
		return
	}
	if addr, err := mail.ParseAddress(form.To); err != nil || addr.Address != form.To {
		fail(fmt.Sprintf("%q isn't a valid email address.", form.To))
		return
	}

	inv := v.Invoice
	rec, err := a.store.CreateInvoiceEmail(r.Context(), inv.ID, form.To, form.Subject)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	data := emailData{
		Invoice:  inv,
		Message:  form.Message,
		LinkURL:  v.PayURL + "?m=" + rec.ID,
		PixelURL: a.publicURL + "/e/" + rec.ID + "/open.gif",
		Button:   "View and pay invoice",
	}
	if inv.Status != store.InvoiceOpen {
		data.Button = "View invoice"
	}
	for _, p := range strings.Split(form.Message, "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			data.Paragraphs = append(data.Paragraphs, p)
		}
	}
	var html, text bytes.Buffer
	if err := emailHTML.Execute(&html, data); err != nil {
		a.fail(w, r, err)
		return
	}
	if err := emailText.Execute(&text, data); err != nil {
		a.fail(w, r, err)
		return
	}

	msg := ledgermail.Message{FromName: inv.Brand.Name, From: a.mailFrom, To: form.To, Subject: form.Subject,
		Text: text.String(), HTML: html.String()}
	if inv.Brand.Email != nil {
		msg.ReplyTo = *inv.Brand.Email
	}
	sendErr := a.mailer.Send(r.Context(), msg)
	if err := a.store.FinishInvoiceEmail(context.WithoutCancel(r.Context()), inv, rec.ID, sendErr); err != nil {
		a.fail(w, r, err)
		return
	}
	if sendErr != nil {
		fail("Couldn't send the email: " + sendErr.Error())
		return
	}
	redirect(w, r, "/admin/invoices/"+inv.ID, "email-sent")
}
