package webhook

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bbangasser/ledger/apps/api/internal/store"
	"github.com/bbangasser/ledger/apps/api/internal/testdb"
)

type receiver struct {
	mu     sync.Mutex
	status int
	got    []*http.Request
	bodies [][]byte
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, req)
	r.bodies = append(r.bodies, b)
	if r.status != 0 {
		http.Error(w, "nope", r.status)
	}
}

func setup(t *testing.T, url string) (*store.Store, *pgxpool.Pool, store.App, *Worker, *time.Time) {
	pool := testdb.New(t)
	st := store.New(pool)
	app, err := st.CreateApp(t.Context(), store.AppInput{Name: "booz", WebhookURL: &url})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	w := NewWorker(st)
	w.Now = func() time.Time { return now }
	return st, pool, app, w, &now
}

// makeDue pulls every pending delivery's next attempt into the past, simulating time passing.
func makeDue(t *testing.T, pool *pgxpool.Pool) {
	if _, err := pool.Exec(t.Context(), `UPDATE webhook_deliveries SET next_attempt_at = now() - interval '1 second' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
}

func TestDeliverSigned(t *testing.T) {
	rcv := &receiver{}
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	st, _, app, w, now := setup(t, srv.URL+"/hook")
	ctx := t.Context()

	if err := st.EnqueueTest(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := w.RunOnce(ctx); n != 1 || err != nil {
		t.Fatalf("RunOnce: %d %v", n, err)
	}
	if len(rcv.got) != 1 {
		t.Fatalf("received %d", len(rcv.got))
	}
	req, body := rcv.got[0], rcv.bodies[0]
	sig := req.Header.Get("Ledger-Signature")
	if want := fmt.Sprintf("t=%d,v1=%s", now.Unix(), Sign(body, app.WebhookSecret, now.Unix())); sig != want {
		t.Fatalf("signature %q, want %q", sig, want)
	}
	var ev map[string]any
	_ = json.Unmarshal(body, &ev)
	if ev["type"] != "ping" || ev["id"] != req.Header.Get("Ledger-Event-Id") || req.Header.Get("Ledger-Event-Type") != "ping" {
		t.Fatalf("event: %v %v", ev, req.Header)
	}

	list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{})
	if d := list[0]; d.Status != store.DeliveryDelivered || d.Attempts != 1 || d.DeliveredAt == nil {
		t.Fatalf("delivery: %+v", d)
	}
	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("delivered events must not be resent")
	}
}

func TestRetriesThenGivesUp(t *testing.T) {
	rcv := &receiver{status: 500}
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	st, pool, app, w, now := setup(t, srv.URL)
	ctx := t.Context()
	_ = st.EnqueueTest(ctx, app.ID)

	w.RunOnce(ctx)
	d := onlyDelivery(t, st)
	if d.Status != store.DeliveryPending || d.Attempts != 1 || d.LastError == nil || !strings.Contains(*d.LastError, "HTTP 500") {
		t.Fatalf("after first failure: %+v", d)
	}
	if got := d.NextAttemptAt.Sub(*now); got < Backoff[0]-time.Second || got > Backoff[0]+time.Second {
		t.Fatalf("first retry in %v, want %v", got, Backoff[0])
	}
	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("should wait for backoff")
	}

	for i := 1; i <= len(Backoff); i++ {
		makeDue(t, pool)
		w.RunOnce(ctx)
	}
	d = onlyDelivery(t, st)
	if d.Status != store.DeliveryFailed || d.Attempts != len(Backoff)+1 {
		t.Fatalf("should give up: %+v", d)
	}
	failed, _ := st.FailedDeliveryCounts(ctx)
	if failed[app.ID] != 1 {
		t.Fatalf("failed counts: %v", failed)
	}

	// A manual retry gets a fresh budget and succeeds once the endpoint recovers.
	rcv.mu.Lock()
	rcv.status = 0
	rcv.mu.Unlock()
	if err := st.RetryDelivery(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	w.RunOnce(ctx)
	if d = onlyDelivery(t, st); d.Status != store.DeliveryDelivered || d.Attempts != 1 {
		t.Fatalf("after manual retry: %+v", d)
	}
}

func TestNoURLAndRedirects(t *testing.T) {
	redirect := httptest.NewServer(http.RedirectHandler("https://elsewhere.example", http.StatusFound))
	defer redirect.Close()
	st, pool, app, w, _ := setup(t, redirect.URL)
	ctx := t.Context()

	_ = st.EnqueueTest(ctx, app.ID)
	w.RunOnce(ctx)
	if d := onlyDelivery(t, st); d.Status != store.DeliveryPending || !strings.Contains(*d.LastError, "HTTP 302") {
		t.Fatalf("redirect should be a failed attempt: %+v", d)
	}

	// Removing the URL fails the delivery outright on its next attempt.
	_ = st.UpdateApp(ctx, app.ID, store.AppInput{Name: app.Name})
	makeDue(t, pool)
	w.RunOnce(ctx)
	if d := onlyDelivery(t, st); d.Status != store.DeliveryFailed || !strings.Contains(*d.LastError, "no webhook URL") {
		t.Fatalf("no URL: %+v", d)
	}
	if err := st.EnqueueTest(ctx, app.ID); err == nil {
		t.Fatal("test event without a URL should be refused")
	}
}

func TestClaimLease(t *testing.T) {
	st, _, app, _, _ := setup(t, "https://unused.example")
	ctx := t.Context()
	for range 3 {
		_ = st.EnqueueTest(ctx, app.ID)
	}
	first, err := st.ClaimDeliveries(ctx, 2, time.Minute)
	if err != nil || len(first) != 2 {
		t.Fatalf("first claim: %d %v", len(first), err)
	}
	second, _ := st.ClaimDeliveries(ctx, 10, time.Minute)
	if len(second) != 1 || second[0].ID == first[0].ID || second[0].ID == first[1].ID {
		t.Fatal("claimed deliveries must not be handed out again during the lease")
	}
	if third, _ := st.ClaimDeliveries(ctx, 10, time.Minute); len(third) != 0 {
		t.Fatal("everything is leased")
	}
}

func onlyDelivery(t *testing.T, st *store.Store) store.Delivery {
	t.Helper()
	list, _, err := st.ListDeliveries(t.Context(), store.DeliveryFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("deliveries: %d %v", len(list), err)
	}
	return list[0]
}
