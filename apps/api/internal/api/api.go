// Package api serves the /v1 JSON API that apps call with their API keys.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/store"
)

type Authenticator interface {
	Authenticate(ctx context.Context, key string) (store.Principal, error)
}

type API struct {
	auth  Authenticator
	store *store.Store
}

func New(auth Authenticator, st *store.Store) *API {
	return &API{auth: auth, store: st}
}

func (a *API) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/me", a.Authed("", a.me))

	mux.Handle("GET /v1/clients", a.Authed("clients:read", a.listClients))
	mux.Handle("GET /v1/clients/{ref}", a.Authed("clients:read", a.getClient))
	mux.Handle("PUT /v1/clients/{ref}", a.Authed("clients:write", a.putClient))

	mux.Handle("GET /v1/brands", a.Authed("invoices:read", a.listBrands))
	mux.Handle("POST /v1/invoices", a.Authed("invoices:write", a.createInvoice))
	mux.Handle("GET /v1/invoices", a.Authed("invoices:read", a.listInvoices))
	mux.Handle("GET /v1/invoices/{id}", a.Authed("invoices:read", a.getInvoice))
	mux.Handle("PATCH /v1/invoices/{id}", a.Authed("invoices:write", a.updateInvoice))
	mux.Handle("POST /v1/invoices/{id}/void", a.Authed("invoices:write", a.voidInvoice))
	mux.Handle("POST /v1/invoices/{id}/payments", a.Authed("payments:write", a.recordPayment))
}

// HandlerFunc is an API handler that has already been authenticated.
type HandlerFunc func(w http.ResponseWriter, r *http.Request, p store.Principal)

// Authed requires a valid API key holding scope (or any valid key when scope is "").
func (a *API) Authed(scope string, h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" {
			unauthorized(w, "missing_api_key", "send your key as `Authorization: Bearer <key>`")
			return
		}
		p, err := a.auth.Authenticate(r.Context(), strings.TrimSpace(key))
		switch {
		case errors.Is(err, store.ErrKeyInvalid):
			unauthorized(w, "invalid_api_key", "API key not recognized")
			return
		case errors.Is(err, store.ErrKeyExpired):
			unauthorized(w, "api_key_expired", "API key has expired")
			return
		case errors.Is(err, store.ErrKeyRevoked):
			unauthorized(w, "api_key_revoked", "API key has been revoked")
			return
		case errors.Is(err, store.ErrAppDisabled):
			unauthorized(w, "app_disabled", "this app has been disabled")
			return
		case err != nil:
			slog.Error("authenticate", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "something went wrong")
			return
		}
		if scope != "" && !p.Has(scope) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":          "insufficient_scope",
				"message":        "this API key lacks the required scope",
				"required_scope": scope,
			})
			return
		}
		ctx := store.WithActor(r.Context(), store.Actor{Kind: "app", Name: p.AppName + " (" + p.KeyName + " key)"})
		h(w, r.WithContext(ctx), p)
	})
}

func (a *API) me(w http.ResponseWriter, r *http.Request, p store.Principal) {
	writeJSON(w, http.StatusOK, struct {
		App       appRef     `json:"app"`
		Key       keyRef     `json:"key"`
		Scopes    []string   `json:"scopes"`
		ExpiresAt *time.Time `json:"expires_at"`
	}{appRef{p.AppID, p.AppName}, keyRef{p.KeyID, p.KeyName}, p.Scopes, p.ExpiresAt})
}

type appRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type keyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func unauthorized(w http.ResponseWriter, code, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="ledger"`)
	writeError(w, http.StatusUnauthorized, code, msg)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
