package store_test

import (
	"errors"
	"regexp"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

func TestCodesRevisionsAndEvents(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := store.WithActor(t.Context(), store.ActorAdmin)
	c, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "Pat"})
	lines := []store.LineInput{{Description: "A", Quantity: 1, UnitAmountCents: 1000}}
	inv, _, err := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: c.ID, Lines: lines})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^INV-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`).MatchString(inv.Label) || inv.Revision != 1 {
		t.Fatalf("label %q revision %d", inv.Label, inv.Revision)
	}
	other, _, _ := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: c.ID, Lines: lines})
	if other.Code == inv.Code {
		t.Fatal("codes should differ")
	}

	// Edits bump the revision; a stale if_revision is refused.
	two := []store.LineInput{{Description: "A", Quantity: 2, UnitAmountCents: 1000}}
	got, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: two, IfRevision: 1})
	if err != nil || got.Revision != 2 {
		t.Fatalf("edit: rev %d %v", got.Revision, err)
	}
	var se *store.StateError
	if _, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: lines, IfRevision: 1}); !errors.As(err, &se) {
		t.Fatalf("stale revision: %v", err)
	}

	st.ApplyCredit(ctx, inv.ID, 500, ptr("Goodwill"))
	if err := st.LogInvoiceViewed(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	st.LogInvoiceViewed(t.Context(), got) // within the hour: not logged again

	events, _, err := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv.ID})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	want := []string{"invoice.viewed", "credit.applied", "invoice.updated", "invoice.created"}
	if len(actions) != len(want) {
		t.Fatalf("events: %v", actions)
	}
	for i := range want {
		if actions[i] != want[i] {
			t.Fatalf("events: %v, want %v", actions, want)
		}
	}
	if events[0].Actor.Kind != "client" || events[0].Actor.Name != "Pat" || events[1].Actor.Kind != "admin" ||
		events[1].Summary != "Applied a credit of $5.00: Goodwill" || events[2].Summary != "Revised "+inv.Label+" to rev 2: total $10.00 → $20.00" ||
		events[3].InvoiceLabel != inv.Label {
		t.Fatalf("event details: %+v", events)
	}

	if pays, _, _ := st.ListEvents(ctx, store.EventFilter{Category: "payment"}); len(pays) != 1 {
		t.Fatalf("payment category: %d", len(pays))
	}
	if cl, _, _ := st.ListEvents(ctx, store.EventFilter{ClientID: c.ID}); len(cl) < 5 {
		t.Fatalf("client events: %d", len(cl))
	}
	page1, more, _ := st.ListEvents(ctx, store.EventFilter{Limit: 2})
	page2, _, _ := st.ListEvents(ctx, store.EventFilter{Limit: 2, Before: page1[1].ID})
	if !more || page2[0].ID >= page1[1].ID {
		t.Fatal("paging by id")
	}
}
