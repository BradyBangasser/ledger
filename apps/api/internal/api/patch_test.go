package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/api"
	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

func TestPatchInvoice(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	ctx := t.Context()
	mux := http.NewServeMux()
	api.New(st, st).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	app, _ := st.CreateApp(ctx, store.AppInput{Name: "booz"})
	other, _ := st.CreateApp(ctx, store.AppInput{Name: "other"})
	_, key, _ := st.CreateKey(ctx, app.ID, store.KeyInput{Name: "prod", Scopes: []string{"clients:write", "invoices:write", "invoices:read", "payments:write"}})
	_, ro, _ := st.CreateKey(ctx, app.ID, store.KeyInput{Name: "ro", Scopes: []string{"invoices:read"}})
	_, otherKey, _ := st.CreateKey(ctx, other.ID, store.KeyInput{Name: "x", Scopes: []string{"invoices:write"}})
	c := client{t, srv, key}

	c.want(201, "PUT", "/v1/clients/p1", map[string]any{"name": "Pat"})
	inv := c.want(201, "POST", "/v1/invoices", map[string]any{"client_ref": "p1", "memo": "Keep me", "due_date": "2027-01-01",
		"lines": []map[string]any{{"description": "Dues", "quantity": 1, "unit_amount_cents": 4500}}})
	path := "/v1/invoices/" + inv["id"].(string)

	// Partial update: only lines change; memo and due date are kept.
	got := c.want(200, "PATCH", path, map[string]any{"lines": []map[string]any{{"description": "Dues", "quantity": 2, "unit_amount_cents": 4500}}, "if_revision": 1})
	if got["total_cents"].(float64) != 9000 || got["revision"].(float64) != 2 || got["memo"] != "Keep me" || got["due_date"] != "2027-01-01" {
		t.Fatalf("after patch: %v", got)
	}
	// null clears; unknown fields and stale revisions are refused.
	if got := c.want(200, "PATCH", path, map[string]any{"memo": nil}); got["memo"] != nil || got["revision"].(float64) != 3 {
		t.Fatalf("clear memo: %v", got)
	}
	c.want(400, "PATCH", path, map[string]any{"client_ref": "someone-else"})
	c.want(409, "PATCH", path, map[string]any{"memo": "x", "if_revision": 1})
	c.want(422, "PATCH", path, map[string]any{"lines": []any{}})
	client{t, srv, ro}.want(403, "PATCH", path, map[string]any{"memo": "x"})
	client{t, srv, otherKey}.want(404, "PATCH", path, map[string]any{"memo": "x"})

	// Paid invoices can't be edited.
	c.want(201, "POST", path+"/payments", map[string]any{"method": "cash", "amount_cents": 9000})
	c.want(409, "PATCH", path, map[string]any{"memo": "late change"})

	// Profiles: listed for apps, chosen per invoice, unknown ids rejected.
	club, _ := st.CreateBrand(ctx, store.BrandInput{Name: "Brew Club"})
	if list := (client{t, srv, ro}).want(200, "GET", "/v1/brands", nil); len(list["data"].([]any)) != 1 {
		t.Fatalf("brands: %v", list)
	}
	branded := c.want(201, "POST", "/v1/invoices", map[string]any{"client_ref": "p1", "brand_id": club.ID,
		"lines": []map[string]any{{"description": "x", "quantity": 1, "unit_amount_cents": 100}}})
	if b := branded["brand"].(map[string]any); b["name"] != "Brew Club" {
		t.Fatalf("invoice brand: %v", b)
	}
	c.want(422, "POST", "/v1/invoices", map[string]any{"client_ref": "p1", "brand_id": "nope",
		"lines": []map[string]any{{"description": "x", "quantity": 1, "unit_amount_cents": 100}}})
	c.want(422, "PATCH", "/v1/invoices/"+branded["id"].(string), map[string]any{"brand_id": "00000000-0000-0000-0000-000000000000"})

	// The event log names the app and key.
	events, _, _ := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv["id"].(string), Category: "invoice"})
	var found bool
	for _, e := range events {
		if e.Action == "invoice.updated" && e.Actor.Kind == "app" && e.Actor.Name == "booz (prod key)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("app actor missing from events: %+v", events)
	}
}
