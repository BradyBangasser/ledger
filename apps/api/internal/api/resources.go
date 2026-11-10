package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/bbangasser/ledger/apps/api/internal/store"
)

// ---- clients ----

type clientBody struct {
	Name  string  `json:"name"`
	Email *string `json:"email"`
}

// putClient creates or updates the client identified by the app's own ref.
func (a *API) putClient(w http.ResponseWriter, r *http.Request, p store.Principal) {
	var body clientBody
	if !decode(w, r, &body) {
		return
	}
	c, created, err := a.store.UpsertClient(r.Context(), p.AppID, r.PathValue("ref"), store.ClientInput{Name: body.Name, Email: body.Email})
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[created], c)
}

func (a *API) getClient(w http.ResponseWriter, r *http.Request, p store.Principal) {
	c, err := a.store.GetClientByRef(r.Context(), p.AppID, r.PathValue("ref"))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (a *API) listClients(w http.ResponseWriter, r *http.Request, p store.Principal) {
	q := r.URL.Query()
	limit, ok := parseLimit(w, q.Get("limit"))
	if !ok {
		return
	}
	clients, more, err := a.store.ListClients(r.Context(), store.ClientFilter{
		AppID: p.AppID, Query: q.Get("q"), StartingAfter: q.Get("starting_after"), Limit: limit,
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page(clients, more))
}

// ---- invoices ----

type invoiceOut struct {
	store.Invoice
	Label  string `json:"label"`
	PayURL string `json:"pay_url"`
}

func (a *API) invoiceOut(inv store.Invoice) invoiceOut {
	return invoiceOut{inv, inv.Label(), a.publicURL + "/pay/" + inv.PayToken}
}

type invoiceBody struct {
	ExternalRef *string           `json:"external_ref"`
	ClientRef   string            `json:"client_ref"`
	Currency    string            `json:"currency"`
	Memo        *string           `json:"memo"`
	DueDate     *string           `json:"due_date"`
	Lines       []store.LineInput `json:"lines"`
}

func (a *API) createInvoice(w http.ResponseWriter, r *http.Request, p store.Principal) {
	var body invoiceBody
	if !decode(w, r, &body) {
		return
	}
	inv, created, err := a.store.CreateInvoice(r.Context(), p.AppID, store.InvoiceInput{
		ExternalRef: body.ExternalRef, ClientRef: body.ClientRef, Currency: body.Currency,
		Memo: body.Memo, DueDate: body.DueDate, Lines: body.Lines,
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[created], a.invoiceOut(inv))
}

func (a *API) getInvoice(w http.ResponseWriter, r *http.Request, p store.Principal) {
	inv, err := a.store.GetInvoice(r.Context(), p.AppID, r.PathValue("id"))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a.invoiceOut(inv))
}

func (a *API) listInvoices(w http.ResponseWriter, r *http.Request, p store.Principal) {
	q := r.URL.Query()
	limit, ok := parseLimit(w, q.Get("limit"))
	if !ok {
		return
	}
	invoices, more, err := a.store.ListInvoices(r.Context(), store.InvoiceFilter{
		AppID: p.AppID, ClientRef: q.Get("client_ref"), Status: q.Get("status"),
		ExternalRef: q.Get("external_ref"), StartingAfter: q.Get("starting_after"), Limit: limit,
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	out := make([]invoiceOut, len(invoices))
	for i, inv := range invoices {
		out[i] = a.invoiceOut(inv)
	}
	writeJSON(w, http.StatusOK, page(out, more))
}

func (a *API) voidInvoice(w http.ResponseWriter, r *http.Request, p store.Principal) {
	inv, err := a.store.VoidInvoice(r.Context(), p.AppID, r.PathValue("id"))
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a.invoiceOut(inv))
}

type paymentBody struct {
	Method      string  `json:"method"`
	AmountCents int64   `json:"amount_cents"`
	Note        *string `json:"note"`
	ExternalRef *string `json:"external_ref"`
}

func (a *API) recordPayment(w http.ResponseWriter, r *http.Request, p store.Principal) {
	var body paymentBody
	if !decode(w, r, &body) {
		return
	}
	id := r.PathValue("id")
	pay, created, err := a.store.RecordPayment(r.Context(), p.AppID, id, store.PaymentInput{
		Method: body.Method, AmountCents: body.AmountCents, Note: body.Note, ExternalRef: body.ExternalRef,
	})
	if err != nil {
		storeError(w, r, err)
		return
	}
	inv, err := a.store.GetInvoice(r.Context(), p.AppID, id)
	if err != nil {
		storeError(w, r, err)
		return
	}
	writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[created], map[string]any{
		"payment": pay, "invoice": a.invoiceOut(inv),
	})
}

// ---- helpers ----

type listPage[T any] struct {
	Data    []T  `json:"data"`
	HasMore bool `json:"has_more"`
}

func page[T any](items []T, more bool) listPage[T] {
	if items == nil {
		items = []T{}
	}
	return listPage[T]{items, more}
}

func parseLimit(w http.ResponseWriter, s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 100 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": "invalid_request", "message": "limit must be between 1 and 100", "field": "limit",
		})
		return 0, false
	}
	return n, true
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body is not valid JSON for this endpoint: "+err.Error())
		return false
	}
	return true
}

func storeError(w http.ResponseWriter, r *http.Request, err error) {
	var input *store.InputError
	var state *store.StateError
	switch {
	case errors.As(err, &input):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": "invalid_request", "message": input.Message, "field": input.Field,
		})
	case errors.As(err, &state):
		writeError(w, http.StatusConflict, "invalid_state", state.Message)
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such resource")
	default:
		slog.Error("api request", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "something went wrong")
	}
}
