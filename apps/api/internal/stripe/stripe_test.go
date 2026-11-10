package stripe

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"id":"evt_1"}`)
	now := time.Unix(1_800_000_000, 0)
	header := fmt.Sprintf("t=%d,v1=%s,v0=ignored", now.Unix(), Sign(body, "whsec_x", now.Unix()))

	if err := VerifySignature(body, header, "whsec_x", now, 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		body   []byte
		header string
		now    time.Time
	}{
		"tampered body": {[]byte(`{"id":"evt_2"}`), header, now},
		"wrong secret":  {body, fmt.Sprintf("t=%d,v1=%s", now.Unix(), Sign(body, "other", now.Unix())), now},
		"stale":         {body, header, now.Add(10 * time.Minute)},
		"empty":         {body, "", now},
	} {
		if err := VerifySignature(c.body, c.header, "whsec_x", c.now, 5*time.Minute); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestCreateCheckoutSession(t *testing.T) {
	var form url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _, _ := r.BasicAuth(); u != "sk_test_123" || r.URL.Path != "/v1/checkout/sessions" {
			http.Error(w, `{"error":{"message":"bad"}}`, 401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(b))
		fmt.Fprint(w, `{"id":"cs_1","url":"https://checkout.stripe.com/c/cs_1"}`)
	}))
	defer srv.Close()

	email := "sam@example.com"
	c := &Client{SecretKey: "sk_test_123", BaseURL: srv.URL}
	s, err := c.CreateCheckoutSession(t.Context(), CheckoutParams{
		InvoiceID: "inv-uuid", Description: "INV-1001", Currency: "usd", AmountCents: 4450,
		CustomerEmail: &email, SuccessURL: "https://x/ok", CancelURL: "https://x/cancel",
	})
	if err != nil || s.URL != "https://checkout.stripe.com/c/cs_1" {
		t.Fatalf("%v %+v", err, s)
	}
	for k, want := range map[string]string{
		"line_items[0][price_data][unit_amount]":    "4450",
		"metadata[invoice_id]":                      "inv-uuid",
		"payment_intent_data[metadata][invoice_id]": "inv-uuid",
		"customer_email":                            "sam@example.com",
		"mode":                                      "payment",
	} {
		if form.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, form.Get(k), want)
		}
	}

	c.SecretKey = "wrong"
	if _, err := c.CreateCheckoutSession(t.Context(), CheckoutParams{}); err == nil {
		t.Fatal("expected error from Stripe")
	}
}
