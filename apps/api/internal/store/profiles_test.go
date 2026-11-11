package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

func ptr(s string) *string { return &s }

func TestEditInvoiceAndCredit(t *testing.T) {
	ctx := t.Context()
	pool := testdb.New(t)
	st := store.New(pool)
	hook := "https://x.example/hook"
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "a", WebhookURL: &hook})
	st.UpsertClient(ctx, app.ID, "p", store.ClientInput{Name: "P"})
	inv, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: []store.LineInput{{Description: "A", Quantity: 1, UnitAmountCents: 10000}}})

	if _, _, err := st.RecordPayment(ctx, app.ID, inv.ID, store.PaymentInput{Method: "cash", AmountCents: 3000}); err != nil {
		t.Fatal(err)
	}
	// Can't edit the total below what's been paid.
	_, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: []store.LineInput{{Description: "A", Quantity: 1, UnitAmountCents: 2000}}})
	var ie *store.InputError
	if !errors.As(err, &ie) {
		t.Fatalf("edit below paid: %v", err)
	}
	got, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Memo: ptr("New memo"), DueDate: ptr("2027-01-31"), Lines: []store.LineInput{
		{Description: "A", Quantity: 2, UnitAmountCents: 4000}, {Description: "B", Quantity: 1, UnitAmountCents: 500},
	}})
	if err != nil || got.TotalCents != 8500 || got.AmountDueCents != 5500 || len(got.Lines) != 2 || *got.Memo != "New memo" || *got.DueDate != "2027-01-31" {
		t.Fatalf("after edit: %+v %v", got, err)
	}

	// Credits: can't exceed the balance; settling the rest marks it paid; it isn't counted as money received.
	if _, err := st.ApplyCredit(ctx, inv.ID, 6000, nil); !errors.As(err, &ie) {
		t.Fatalf("over-credit: %v", err)
	}
	if _, err := st.ApplyCredit(ctx, inv.ID, 5500, ptr("Loyalty discount")); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetInvoice(ctx, "", inv.ID)
	if got.Status != store.InvoicePaid || got.PaidCents() != 3000 || got.CreditCents() != 5500 {
		t.Fatalf("after credit: status %s paid %d credit %d", got.Status, got.PaidCents(), got.CreditCents())
	}
	if _, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: []store.LineInput{{Description: "A", Quantity: 1, UnitAmountCents: 100}}}); err == nil {
		t.Fatal("paid invoices can't be edited")
	}
	o, _ := st.Overview(ctx)
	if o.Paid30dCents != 3000 {
		t.Fatalf("credits counted as collected: %d", o.Paid30dCents)
	}

	// Editing so the total equals what's paid marks the invoice paid and notifies the app.
	inv2, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: []store.LineInput{{Description: "X", Quantity: 1, UnitAmountCents: 5000}}})
	st.RecordPayment(ctx, app.ID, inv2.ID, store.PaymentInput{Method: "cash", AmountCents: 2000})
	got, _ = st.UpdateInvoice(ctx, "", inv2.ID, store.InvoiceEdit{Lines: []store.LineInput{{Description: "X", Quantity: 1, UnitAmountCents: 2000}}})
	if got.Status != store.InvoicePaid {
		t.Fatalf("edit to paid amount: %s", got.Status)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE type = 'invoice.updated'`).Scan(&n)
	if n != 2 {
		t.Fatalf("invoice.updated events: %d", n)
	}

	// The API can't record credits.
	if _, _, err := st.RecordPayment(ctx, app.ID, inv2.ID, store.PaymentInput{Method: "credit", AmountCents: 1}); err == nil {
		t.Fatal("API should not accept credit")
	}
}

func TestProfilesAndRelations(t *testing.T) {
	ctx := t.Context()
	st := store.New(testdb.New(t))
	sam, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "Sam", Email: ptr("sam@example.com"), Phone: ptr("555-0100")})
	acme, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "Acme", Kind: "business"})
	if sam.Kind != "person" || *sam.Phone != "555-0100" || !acme.IsBusiness() {
		t.Fatalf("created: %+v %+v", sam, acme)
	}

	today := time.Now().UTC()
	bday := today.AddDate(-30, 0, 3).Format("2006-01-02") // turns 30 in 3 days
	err := st.UpdateClient(ctx, sam.ID, store.ClientProfile{Kind: "person", Name: "Sam Smith", Email: ptr("sam@example.com"),
		Phone: ptr("555-0100"), Birthday: &bday, Address: ptr("1 Main St\nSpringfield"), Website: ptr("https://sam.example"), Notes: ptr("Prefers Venmo")})
	if err != nil {
		t.Fatal(err)
	}
	sam, _ = st.GetClient(ctx, "", sam.ID)
	if sam.Age(today) != 29 || *sam.Notes != "Prefers Venmo" || *sam.Address != "1 Main St\nSpringfield" {
		t.Fatalf("profile: %+v age %d", sam, sam.Age(today))
	}
	if err := st.UpdateClient(ctx, sam.ID, store.ClientProfile{Name: "Sam", Birthday: ptr("2999-01-01")}); err == nil {
		t.Fatal("future birthday should be rejected")
	}
	// Businesses don't have birthdays.
	st.UpdateClient(ctx, acme.ID, store.ClientProfile{Kind: "business", Name: "Acme", Birthday: ptr("1990-01-01")})
	if acme, _ = st.GetClient(ctx, "", acme.ID); acme.Birthday != nil {
		t.Fatal("business kept a birthday")
	}

	soon, _ := st.UpcomingBirthdays(ctx, 14)
	if len(soon) != 1 || soon[0].ID != sam.ID {
		t.Fatalf("upcoming birthdays: %+v", soon)
	}
	if none, _ := st.UpcomingBirthdays(ctx, 1); len(none) != 0 {
		t.Fatal("birthday is 3 days out")
	}

	// Relations read correctly from both sides, and a pair can't be added twice.
	if err := st.AddRelation(ctx, sam.ID, acme.ID, "Employer", "Employee"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRelation(ctx, acme.ID, sam.ID, "Owner", ""); err == nil {
		t.Fatal("duplicate pair should be rejected")
	}
	if err := st.AddRelation(ctx, sam.ID, sam.ID, "Self", ""); err == nil {
		t.Fatal("self relation should be rejected")
	}
	fromSam, _ := st.ListRelations(ctx, sam.ID)
	fromAcme, _ := st.ListRelations(ctx, acme.ID)
	if len(fromSam) != 1 || fromSam[0].Label != "Employer" || fromSam[0].Other.Name != "Acme" ||
		len(fromAcme) != 1 || fromAcme[0].Label != "Employee" || fromAcme[0].Other.Name != "Sam Smith" {
		t.Fatalf("relations: %+v / %+v", fromSam, fromAcme)
	}
	other, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "Other"})
	if err := st.DeleteRelation(ctx, other.ID, fromSam[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("unrelated client can't delete the relation")
	}
	if err := st.DeleteRelation(ctx, acme.ID, fromSam[0].ID); err != nil {
		t.Fatal(err)
	}
	if rels, _ := st.ListRelations(ctx, sam.ID); len(rels) != 0 {
		t.Fatal("relation not deleted")
	}

	// Search covers phone numbers.
	if found, _, _ := st.ListClients(ctx, store.ClientFilter{Query: "0100"}); len(found) != 1 {
		t.Fatalf("phone search: %d", len(found))
	}
}
