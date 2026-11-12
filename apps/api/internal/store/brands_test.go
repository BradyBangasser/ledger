package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

func TestBrands(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	st.PublicURL = "https://invoices.bangasser.dev"
	ctx := t.Context()

	// First run: the default profile comes from config and adopts a logo uploaded earlier.
	pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('logo', '{"storage_key":"branding/old","content_type":"image/png","version":"v1"}')`)
	if id, hasLogo, err := st.EnsureDefaultBrand(ctx, "Brady Bangasser", "brady@bangasser.dev"); err != nil || id == "" || !hasLogo {
		t.Fatalf("ensure default: %q %v %v", id, hasLogo, err)
	}
	st.EnsureDefaultBrand(ctx, "Someone Else", "") // no-op once a default exists
	brands, _ := st.ListBrands(ctx)
	if len(brands) != 1 || brands[0].Name != "Brady Bangasser" || !brands[0].IsDefault || brands[0].LogoKey != "branding/old" ||
		brands[0].LogoURL != "https://invoices.bangasser.dev/branding/old" {
		t.Fatalf("default brand: %+v", brands)
	}
	if logo, _ := st.GetLogo(ctx); logo != nil {
		t.Fatal("legacy logo setting should be removed")
	}
	def := brands[0]

	club, err := st.CreateBrand(ctx, store.BrandInput{Name: "Boozasser Brew Club", Email: ptr("club@boozasser.dev"), Website: ptr("https://boozasser.dev")})
	if err != nil || club.IsDefault {
		t.Fatalf("create: %+v %v", club, err)
	}
	if _, err := st.CreateBrand(ctx, store.BrandInput{Name: "Bad", Website: ptr("not a url")}); err == nil {
		t.Fatal("bad website should be rejected")
	}

	// Which profile an invoice gets: requested > app's > default.
	app, _ := st.CreateApp(ctx, store.AppInput{Name: "booz"})
	st.UpsertClient(ctx, app.ID, "p", store.ClientInput{Name: "P"})
	direct, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "D"})
	lines := []store.LineInput{{Description: "x", Quantity: 1, UnitAmountCents: 100}}

	inv, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: lines})
	if inv.Brand.ID != def.ID {
		t.Fatalf("app without a profile should use the default, got %s", inv.Brand.Name)
	}
	st.UpdateApp(ctx, app.ID, store.AppInput{Name: "booz", BrandID: club.ID})
	inv, _, _ = st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: lines})
	if inv.Brand.Name != "Boozasser Brew Club" || *inv.Brand.Email != "club@boozasser.dev" {
		t.Fatalf("app profile: %+v", inv.Brand)
	}
	explicit, _, _ := st.CreateInvoice(ctx, app.ID, store.InvoiceInput{ClientRef: "p", Lines: lines, BrandID: def.ID})
	if explicit.Brand.ID != def.ID {
		t.Fatal("requested profile should win")
	}
	if _, _, err := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: direct.ID, Lines: lines, BrandID: "00000000-0000-0000-0000-000000000000"}); err == nil {
		t.Fatal("unknown profile should be rejected")
	}
	// Changing the app's profile later doesn't change invoices already sent.
	st.UpdateApp(ctx, app.ID, store.AppInput{Name: "booz"})
	if again, _ := st.GetInvoice(ctx, "", inv.ID); again.Brand.ID != club.ID {
		t.Fatal("existing invoice changed profile")
	}

	// Editing can switch the profile, and the history says so.
	edited, err := st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: lines, BrandID: &def.ID})
	if err != nil || edited.Brand.ID != def.ID || edited.Revision != 2 {
		t.Fatalf("switch profile: %+v %v", edited.Brand, err)
	}
	events, _, _ := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv.ID, Category: "invoice"})
	if !strings.Contains(events[0].Summary, "from Brady Bangasser") {
		t.Fatalf("edit summary: %q", events[0].Summary)
	}

	// The default can't be deleted; deleting another falls back to the default.
	var se *store.StateError
	if _, err := st.DeleteBrand(ctx, def.ID); !errors.As(err, &se) {
		t.Fatalf("delete default: %v", err)
	}
	if _, err := st.DeleteBrand(ctx, club.ID); err != nil {
		t.Fatal(err)
	}
	if again, _ := st.GetInvoice(ctx, "", explicit.ID); again.Brand.ID != def.ID {
		t.Fatal("should fall back to default")
	}
	club2, _ := st.CreateBrand(ctx, store.BrandInput{Name: "Club"})
	if err := st.SetDefaultBrand(ctx, club2.ID); err != nil {
		t.Fatal(err)
	}
	if brands, _ = st.ListBrands(ctx); !brands[0].IsDefault || brands[0].ID != club2.ID || brands[1].IsDefault {
		t.Fatalf("default switch: %+v", brands)
	}
}

func TestLongCodes(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	c, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "X"})
	inv, _, _ := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: c.ID, Lines: []store.LineInput{{Description: "x", Quantity: 1, UnitAmountCents: 1}}})
	if len(inv.Code) != 12 || len(inv.Label) != len("INV-XXXX-XXXX-XXXX") {
		t.Fatalf("code %q label %q", inv.Code, inv.Label)
	}
}

func TestSenderIsFrozen(t *testing.T) {
	st := store.New(testdb.New(t))
	ctx := t.Context()
	id, _, _ := st.EnsureDefaultBrand(ctx, "Brady Bangasser", "old@bangasser.dev")
	c, _ := st.FindOrCreateDirectClient(ctx, store.ClientInput{Name: "X"})
	lines := []store.LineInput{{Description: "x", Quantity: 1, UnitAmountCents: 100}}
	inv, _, _ := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: c.ID, Lines: lines})

	st.UpdateBrand(ctx, id, store.BrandInput{Name: "Bangasser LLC", Email: ptr("new@bangasser.dev")})
	st.SetBrandLogo(ctx, id, "branding/"+id+"/newlogo", "image/png", "2")
	got, _ := st.GetInvoice(ctx, "", inv.ID)
	if got.Brand.Name != "Brady Bangasser" || *got.Brand.Email != "old@bangasser.dev" || got.Brand.LogoURL != "" {
		t.Fatalf("issued invoice changed with the profile: %+v", got.Brand)
	}
	// An ordinary edit keeps the frozen details; refreshing picks up the profile's current ones.
	got, _ = st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: lines})
	if got.Brand.Name != "Brady Bangasser" {
		t.Fatal("edit should not refresh the sender")
	}
	got, _ = st.UpdateInvoice(ctx, "", inv.ID, store.InvoiceEdit{Lines: lines, RefreshSender: true})
	if got.Brand.Name != "Bangasser LLC" || *got.Brand.Email != "new@bangasser.dev" || got.Brand.LogoURL != "/branding/"+id+"/newlogo" {
		t.Fatalf("refresh: %+v", got.Brand)
	}
	events, _, _ := st.ListEvents(ctx, store.EventFilter{InvoiceID: inv.ID, Category: "invoice"})
	if !strings.Contains(events[0].Summary, "sender details refreshed") {
		t.Fatalf("summary: %q", events[0].Summary)
	}
	// New invoices get the current details.
	fresh, _, _ := st.CreateInvoice(ctx, "", store.InvoiceInput{ClientID: c.ID, Lines: lines})
	if fresh.Brand.Name != "Bangasser LLC" {
		t.Fatal("new invoice should use current profile")
	}
}
