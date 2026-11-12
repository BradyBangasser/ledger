// Package config loads ledger's settings from the environment.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	DatabaseURL   string
	Port          int
	PublicURL     string // base URL for pay links and Stripe redirects
	BusinessName  string // shown on invoices and the pay page
	BusinessEmail string // optional contact address shown on invoices

	// Optional: a blank value hides that payment option.
	StripeSecretKey     string
	StripeWebhookSecret string
	VenmoHandle         string

	// Admin UI. A blank password disables it. A blank session secret means a random one per
	// process, so restarting the server signs everyone out.
	AdminPassword string
	SessionSecret string

	// FilesDir is where uploaded files are stored (until S3 is configured).
	FilesDir string

	// Sending invoice emails. Email is off unless SMTPHost and MailFrom are set.
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	MailFrom     string // e.g. invoices@bangasser.dev
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL:         get("DATABASE_URL", "postgres://ledger:ledger@localhost:5433/ledger"),
		PublicURL:           get("PUBLIC_URL", "http://localhost:8787"),
		BusinessName:        get("BUSINESS_NAME", "Ledger"),
		BusinessEmail:       os.Getenv("BUSINESS_EMAIL"),
		StripeSecretKey:     os.Getenv("STRIPE_SECRET_KEY"),
		StripeWebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
		VenmoHandle:         os.Getenv("VENMO_HANDLE"),
		AdminPassword:       os.Getenv("ADMIN_PASSWORD"),
		SessionSecret:       os.Getenv("SESSION_SECRET"),
		FilesDir:            get("FILES_DIR", "data/files"),
		SMTPHost:            os.Getenv("SMTP_HOST"),
		SMTPUsername:        os.Getenv("SMTP_USERNAME"),
		SMTPPassword:        os.Getenv("SMTP_PASSWORD"),
		MailFrom:            os.Getenv("MAIL_FROM"),
	}

	port, err := strconv.Atoi(get("PORT", "8787"))
	if err != nil {
		return c, fmt.Errorf("PORT: %w", err)
	}
	c.Port = port
	if c.SMTPPort, err = strconv.Atoi(get("SMTP_PORT", "587")); err != nil {
		return c, fmt.Errorf("SMTP_PORT: %w", err)
	}

	if u, err := url.Parse(c.PublicURL); err != nil || u.Scheme == "" || u.Host == "" {
		return c, fmt.Errorf("PUBLIC_URL must be an absolute URL, got %q", c.PublicURL)
	}
	return c, nil
}

func (c Config) HTTPS() bool { return strings.HasPrefix(c.PublicURL, "https://") }

// StripeEnabled needs both keys: without the webhook secret, card payments would never be recorded.
func (c Config) StripeEnabled() bool { return c.StripeSecretKey != "" && c.StripeWebhookSecret != "" }
func (c Config) VenmoEnabled() bool  { return c.VenmoHandle != "" }

func get(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func (c Config) EmailEnabled() bool { return c.SMTPHost != "" && c.MailFrom != "" }
