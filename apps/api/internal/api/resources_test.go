package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/api"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

type client struct {
	t   *testing.T
	srv *httptest.Server
	key string
}

func (c client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, &buf)
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (c client) want(status int, method, path string, body any) map[string]any {
	c.t.Helper()
	got, out := c.do(method, path, body)
	if got != status {
		c.t.Fatalf("%s %s: status %d, want %d: %v", method, path, got, status, out)
	}
	return out
}

func TestClientsAndInvoices(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	st.PublicURL = "https://ledger.test"
	ctx := t.Context()
	mux := http.NewServeMux()
	api.New(st, st).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	hook := "https://booz.example/hook"
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "boozasser", WebhookURL: &hook})
	other, _ := st.CreateApp(ctx, store.AppInput{Name: "other"})
	all := []string{"clients:read", "clients:write", "invoices:read", "invoices:write", "payments:write"}
	_, full, _ := st.CreateKey(ctx, app.ID, store.KeyInput{Name: "full", Scopes: all})
	_, readOnly, _ := st.CreateKey(ctx, app.ID, store.KeyInput{Name: "ro", Scopes: []string{"invoices:read"}})
	_, otherKey, _ := st.CreateKey(ctx, other.ID, store.KeyInput{Name: "x", Scopes: all})
	c := client{t, srv, full}
	ro := client{t, srv, readOnly}
	stranger := client{t, srv, otherKey}

	// Clients: upsert by the app's own ref.
	cl := c.want(201, "PUT", "/v1/clients/person-42", map[string]any{"name": "Sam", "email": "sam@example.com"})
	if cl["external_ref"] != "person-42" || cl["balance_cents"].(float64) != 0 {
		t.Fatalf("client: %v", cl)
	}
	c.want(200, "PUT", "/v1/clients/person-42", map[string]any{"name": "Sam Smith"})
	if got := c.want(200, "GET", "/v1/clients/person-42", nil); got["name"] != "Sam Smith" || got["email"] != nil {
		t.Fatalf("updated client: %v", got)
	}
	c.want(422, "PUT", "/v1/clients/bad", map[string]any{"name": "X", "email": "not-an-email"})
	c.want(400, "PUT", "/v1/clients/bad", map[string]any{"name": "X", "nickname": "y"})
	stranger.want(404, "GET", "/v1/clients/person-42", nil)
	ro.want(403, "GET", "/v1/clients/person-42", nil)

	// Invoices.
	inv := map[string]any{
		"external_ref": "order-1", "client_ref": "person-42", "memo": "October dues", "due_date": "2026-12-01",
		"lines": []map[string]any{
			{"description": "Dues", "quantity": 1, "unit_amount_cents": 5000},
			{"description": "Pint glass", "quantity": 2, "unit_amount_cents": 750},
			{"description": "Member discount", "quantity": 1, "unit_amount_cents": -500},
		},
	}
	got := c.want(422, "POST", "/v1/invoices", map[string]any{"client_ref": "nobody", "lines": inv["lines"]})
	if got["field"] != "client_ref" {
		t.Fatalf("missing client error: %v", got)
	}
	c.want(422, "POST", "/v1/invoices", map[string]any{"client_ref": "person-42", "lines": []any{}})
	c.want(422, "POST", "/v1/invoices", map[string]any{"client_ref": "person-42", "currency": "eur", "lines": inv["lines"]})
	ro.want(403, "POST", "/v1/invoices", inv)

	created := c.want(201, "POST", "/v1/invoices", inv)
	id := created["id"].(string)
	if created["total_cents"].(float64) != 6000 || created["amount_due_cents"].(float64) != 6000 || created["status"] != "open" {
		t.Fatalf("created invoice: %v", created)
	}
	if !strings.HasPrefix(created["pay_url"].(string), "https://ledger.test/pay/") || !strings.HasPrefix(created["label"].(string), "INV-") {
		t.Fatalf("pay_url/label: %v", created)
	}
	if lines := created["lines"].([]any); len(lines) != 3 || lines[2].(map[string]any)["amount_cents"].(float64) != -500 {
		t.Fatalf("lines: %v", lines)
	}
	// Retrying with the same external_ref returns the same invoice.
	if again := c.want(200, "POST", "/v1/invoices", inv); again["id"] != id {
		t.Fatal("idempotent create returned a different invoice")
	}
	ro.want(200, "GET", "/v1/invoices/"+id, nil)
	stranger.want(404, "GET", "/v1/invoices/"+id, nil)
	stranger.want(404, "POST", "/v1/invoices/"+id+"/void", nil)
	c.want(404, "GET", "/v1/invoices/nope", nil)
	if got := c.want(200, "GET", "/v1/clients/person-42", nil); got["balance_cents"].(float64) != 6000 {
		t.Fatalf("balance: %v", got)
	}

	// Payments.
	pay := "/v1/invoices/" + id + "/payments"
	c.want(422, "POST", pay, map[string]any{"method": "card", "amount_cents": 100})
	c.want(422, "POST", pay, map[string]any{"method": "venmo", "amount_cents": 0})
	if got := c.want(422, "POST", pay, map[string]any{"method": "cash", "amount_cents": 6001}); !strings.Contains(got["message"].(string), "$60.00") {
		t.Fatalf("overpay message: %v", got)
	}
	ro.want(403, "POST", pay, map[string]any{"method": "cash", "amount_cents": 100})

	first := c.want(201, "POST", pay, map[string]any{"method": "venmo", "amount_cents": 2500, "external_ref": "venmo-abc", "note": "@sam"})
	if first["invoice"].(map[string]any)["amount_due_cents"].(float64) != 3500 {
		t.Fatalf("after partial: %v", first)
	}
	retry := c.want(200, "POST", pay, map[string]any{"method": "venmo", "amount_cents": 2500, "external_ref": "venmo-abc"})
	if retry["payment"].(map[string]any)["id"] != first["payment"].(map[string]any)["id"] {
		t.Fatal("payment retry created a duplicate")
	}
	c.want(409, "POST", "/v1/invoices/"+id+"/void", nil) // has payments
	paid := c.want(201, "POST", pay, map[string]any{"method": "cash", "amount_cents": 3500})
	if pi := paid["invoice"].(map[string]any); pi["status"] != "paid" || pi["paid_at"] == nil || pi["amount_due_cents"].(float64) != 0 {
		t.Fatalf("after full payment: %v", pi)
	}
	c.want(409, "POST", pay, map[string]any{"method": "cash", "amount_cents": 1})

	// Void an unpaid invoice; voiding again is a no-op; it then refuses payments.
	second := c.want(201, "POST", "/v1/invoices", map[string]any{"client_ref": "person-42", "lines": []map[string]any{{"description": "Fee", "quantity": 1, "unit_amount_cents": 1000}}})
	sid := second["id"].(string)
	if v := c.want(200, "POST", "/v1/invoices/"+sid+"/void", nil); v["status"] != "void" || v["amount_due_cents"].(float64) != 0 {
		t.Fatalf("void: %v", v)
	}
	c.want(200, "POST", "/v1/invoices/"+sid+"/void", nil)
	c.want(409, "POST", "/v1/invoices/"+sid+"/payments", map[string]any{"method": "cash", "amount_cents": 1000})

	// Listing, filtering and pagination.
	list := c.want(200, "GET", "/v1/invoices?limit=1", nil)
	if data := list["data"].([]any); len(data) != 1 || list["has_more"] != true || data[0].(map[string]any)["id"] != sid {
		t.Fatalf("page 1: %v", list)
	}
	list = c.want(200, "GET", "/v1/invoices?limit=1&starting_after="+sid, nil)
	if data := list["data"].([]any); len(data) != 1 || list["has_more"] != false || data[0].(map[string]any)["id"] != id {
		t.Fatalf("page 2: %v", list)
	}
	if list := c.want(200, "GET", "/v1/invoices?status=paid", nil); len(list["data"].([]any)) != 1 {
		t.Fatalf("status filter: %v", list)
	}
	if list := c.want(200, "GET", "/v1/invoices?external_ref=order-1", nil); len(list["data"].([]any)) != 1 {
		t.Fatalf("ref filter: %v", list)
	}
	c.want(422, "GET", "/v1/invoices?status=bogus", nil)
	c.want(422, "GET", "/v1/invoices?limit=1000", nil)
	if list := stranger.want(200, "GET", "/v1/invoices", nil); len(list["data"].([]any)) != 0 {
		t.Fatal("other app can see invoices")
	}
	if list := c.want(200, "GET", "/v1/clients?q=smith", nil); len(list["data"].([]any)) != 1 {
		t.Fatalf("client search: %v", list)
	}

	// Webhooks were queued for the app with a webhook URL.
	var types []string
	rows, _ := pool.Query(ctx, `SELECT type FROM webhook_deliveries WHERE app_id = $1 ORDER BY created_at`, app.ID)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		types = append(types, s)
	}
	slices.Sort(types) // events from one transaction share a timestamp, so compare as a multiset
	want := "invoice.created invoice.created invoice.paid invoice.voided payment.created payment.created"
	if strings.Join(types, " ") != want {
		t.Fatalf("webhooks queued: %v", types)
	}

	// Webhook invoices match API invoices, including label and pay_url.
	var payload struct {
		Data struct {
			Invoice map[string]any `json:"invoice"`
		} `json:"data"`
	}
	if err := pool.QueryRow(ctx, `SELECT payload FROM webhook_deliveries WHERE type = 'invoice.paid'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if hooked := payload.Data.Invoice; hooked["pay_url"] != created["pay_url"] || hooked["label"] != created["label"] {
		t.Fatalf("webhook invoice: %v", hooked)
	}
}
