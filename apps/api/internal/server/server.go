// Package server wires ledger's HTTP routes.
package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bbangasser/ledger/apps/api/internal/admin"
	"github.com/bbangasser/ledger/apps/api/internal/api"
	"github.com/bbangasser/ledger/apps/api/internal/config"
	"github.com/bbangasser/ledger/apps/api/internal/files"
	"github.com/bbangasser/ledger/apps/api/internal/pay"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/stripe"
	"github.com/bbangasser/ledger/apps/api/internal/ui"
)

func New(cfg config.Config, pool *pgxpool.Pool) (http.Handler, error) {
	st := store.New(pool)
	st.PublicURL = cfg.PublicURL
	if err := st.EnsureDefaultBrand(context.Background(), cfg.BusinessName, cfg.BusinessEmail); err != nil {
		return nil, fmt.Errorf("create default business profile: %w", err)
	}
	fileStore := files.Disk{Dir: cfg.FilesDir}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "db unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	api.New(st, st).Register(mux)
	mux.Handle("GET /static/", ui.Handler())

	sessionKey := []byte(cfg.SessionSecret)
	if len(sessionKey) == 0 {
		sessionKey = make([]byte, 32)
		_, _ = rand.Read(sessionKey)
		if cfg.AdminPassword != "" {
			slog.Warn("SESSION_SECRET is not set; admin sessions will not survive a restart")
		}
	}
	if cfg.AdminPassword == "" {
		slog.Warn("ADMIN_PASSWORD is not set; the admin UI is disabled")
	}
	adm, err := admin.New(st, admin.Config{
		Password:      cfg.AdminPassword,
		SessionKey:    sessionKey,
		SecureCookies: cfg.HTTPS(),
		BusinessName:  cfg.BusinessName,
		BusinessEmail: cfg.BusinessEmail,
		PublicURL:     cfg.PublicURL,
		Files:         fileStore,
	})
	if err != nil {
		return nil, err
	}
	adm.Register(mux)

	payCfg := pay.Config{
		BusinessName:        cfg.BusinessName,
		BusinessEmail:       cfg.BusinessEmail,
		PublicURL:           cfg.PublicURL,
		StripeWebhookSecret: cfg.StripeWebhookSecret,
		VenmoHandle:         cfg.VenmoHandle,
		Files:               fileStore,
	}
	if cfg.StripeEnabled() {
		payCfg.Stripe = &stripe.Client{SecretKey: cfg.StripeSecretKey}
	} else if cfg.StripeSecretKey != "" || cfg.StripeWebhookSecret != "" {
		slog.Warn("card payments are off: set both STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET")
	}
	payPages, err := pay.New(st, payCfg)
	if err != nil {
		return nil, err
	}
	payPages.Register(mux)

	return mux, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
