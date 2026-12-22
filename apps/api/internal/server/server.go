// Package server wires ledger's HTTP routes.
package server

import (
	"bytes"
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
	ledgermail "github.com/bbangasser/ledger/apps/api/internal/mail"
	"github.com/bbangasser/ledger/apps/api/internal/pay"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/stripe"
	"github.com/bbangasser/ledger/apps/api/internal/ui"
)

func New(cfg config.Config, pool *pgxpool.Pool) (http.Handler, error) {
	st := store.New(pool)
	st.PublicURL = cfg.PublicURL
	fileStore := files.Disk{Dir: cfg.FilesDir}
	if id, hasLogo, err := st.EnsureDefaultBrand(context.Background(), cfg.BusinessName, cfg.BusinessEmail); err != nil {
		return nil, fmt.Errorf("create default business profile: %w", err)
	} else if id != "" && !hasLogo {
		// New install: start the default profile with the site logo.
		key := files.NewKey("branding/" + id)
		if err := fileStore.Put(context.Background(), key, bytes.NewReader(ui.Logo())); err != nil {
			return nil, err
		}
		if _, err := st.SetBrandLogo(context.Background(), id, key, "image/svg+xml", "1"); err != nil {
			return nil, err
		}
		darkKey := files.NewKey("branding/" + id)
		if err := fileStore.Put(context.Background(), darkKey, bytes.NewReader(ui.LogoDark())); err != nil {
			return nil, err
		}
		if err := st.SetBrandDarkLogo(context.Background(), id, darkKey, "image/svg+xml"); err != nil {
			return nil, err
		}
	}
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
	var mailer ledgermail.Sender
	if cfg.EmailEnabled() {
		mailer = ledgermail.SMTP{Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword}
	} else {
		slog.Info("email is off: set SMTP_HOST and MAIL_FROM to send invoices from ledger")
	}
	adm, err := admin.New(st, admin.Config{
		Password:      cfg.AdminPassword,
		SessionKey:    sessionKey,
		SecureCookies: cfg.HTTPS(),
		BusinessName:  cfg.BusinessName,
		BusinessEmail: cfg.BusinessEmail,
		PublicURL:     cfg.PublicURL,
		Files:         fileStore,
		Mailer:        mailer,
		MailFrom:      cfg.MailFrom,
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
