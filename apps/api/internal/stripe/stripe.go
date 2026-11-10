// Package stripe is a minimal client for the two Stripe features ledger uses:
// Checkout Sessions and signed webhooks.
package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	SecretKey string
	BaseURL   string // defaults to https://api.stripe.com
	HTTP      *http.Client
}

type CheckoutParams struct {
	InvoiceID     string
	Description   string // shown as the line item name, e.g. "INV-1001 · Brady Bangasser"
	Currency      string
	AmountCents   int64
	CustomerEmail *string
	SuccessURL    string
	CancelURL     string
}

type CheckoutSession struct {
	ID            string            `json:"id"`
	URL           string            `json:"url"`
	PaymentStatus string            `json:"payment_status"`
	AmountTotal   int64             `json:"amount_total"`
	Currency      string            `json:"currency"`
	PaymentIntent string            `json:"payment_intent"`
	Metadata      map[string]string `json:"metadata"`
}

// CreateCheckoutSession starts a hosted Checkout page for one invoice payment.
func (c *Client) CreateCheckoutSession(ctx context.Context, p CheckoutParams) (CheckoutSession, error) {
	form := url.Values{
		"mode":                 {"payment"},
		"success_url":          {p.SuccessURL},
		"cancel_url":           {p.CancelURL},
		"client_reference_id":  {p.InvoiceID},
		"metadata[invoice_id]": {p.InvoiceID},
		"payment_intent_data[metadata][invoice_id]":     {p.InvoiceID},
		"line_items[0][quantity]":                       {"1"},
		"line_items[0][price_data][currency]":           {p.Currency},
		"line_items[0][price_data][unit_amount]":        {strconv.FormatInt(p.AmountCents, 10)},
		"line_items[0][price_data][product_data][name]": {p.Description},
	}
	if p.CustomerEmail != nil {
		form.Set("customer_email", *p.CustomerEmail)
	}

	base := c.BaseURL
	if base == "" {
		base = "https://api.stripe.com"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return CheckoutSession{}, err
	}
	req.SetBasicAuth(c.SecretKey, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return CheckoutSession{}, fmt.Errorf("stripe: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return CheckoutSession{}, fmt.Errorf("stripe: %s: %s", resp.Status, e.Error.Message)
	}
	var s CheckoutSession
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return CheckoutSession{}, fmt.Errorf("stripe: decode session: %w", err)
	}
	return s, nil
}

type Event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

var ErrBadSignature = errors.New("stripe: invalid webhook signature")

// VerifySignature checks a Stripe-Signature header against the raw request body.
func VerifySignature(payload []byte, header, secret string, now time.Time, tolerance time.Duration) error {
	var ts int64
	var sigs []string
	for part := range strings.SplitSeq(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			sigs = append(sigs, v)
		}
	}
	if ts == 0 || len(sigs) == 0 {
		return ErrBadSignature
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return fmt.Errorf("%w: timestamp outside tolerance", ErrBadSignature)
	}
	expected := Sign(payload, secret, ts)
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(expected)) {
			return nil
		}
	}
	return ErrBadSignature
}

// Sign computes the v1 signature for a payload at a timestamp (used by VerifySignature and tests).
func Sign(payload []byte, secret string, ts int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%d.", ts)
	m.Write(payload)
	return hex.EncodeToString(m.Sum(nil))
}
