// Package webhook delivers queued events to apps' webhook URLs, signed and with retries.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bbangasser/ledger/apps/api/internal/store"
)

// Backoff is the wait after each failed attempt; after the last one the delivery is marked failed.
// Total retry window is about 2.5 days.
var Backoff = []time.Duration{
	30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour,
	12 * time.Hour, 12 * time.Hour, 12 * time.Hour,
}

const (
	batchSize      = 20
	lease          = time.Minute
	requestTimeout = 10 * time.Second
)

type Worker struct {
	Store    *store.Store
	HTTP     *http.Client
	Interval time.Duration // how often to poll when idle
	Now      func() time.Time
}

func NewWorker(st *store.Store) *Worker {
	return &Worker{
		Store: st,
		HTTP: &http.Client{
			Timeout: requestTimeout,
			// Don't follow redirects: the configured URL is the one we sign for.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Interval: 2 * time.Second,
		Now:      time.Now,
	}
}

// Run delivers webhooks until ctx is canceled.
func (w *Worker) Run(ctx context.Context) {
	slog.Info("webhook worker started")
	for {
		n, err := w.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("webhook worker", "err", err)
		}
		if n == batchSize {
			continue // more may be waiting
		}
		select {
		case <-ctx.Done():
			slog.Info("webhook worker stopped")
			return
		case <-time.After(w.Interval):
		}
	}
}

// RunOnce claims one batch of due deliveries and attempts each, returning how many it claimed.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	batch, err := w.Store.ClaimDeliveries(ctx, batchSize, lease)
	if err != nil {
		return 0, err
	}
	var wg sync.WaitGroup
	for _, d := range batch {
		wg.Go(func() { w.attempt(context.WithoutCancel(ctx), d) })
	}
	wg.Wait()
	return len(batch), nil
}

func (w *Worker) attempt(ctx context.Context, d store.Delivery) {
	err := w.send(ctx, d)
	if err == nil {
		if err := w.Store.MarkDelivered(ctx, d.ID); err != nil {
			slog.Error("mark webhook delivered", "id", d.ID, "err", err)
		}
		return
	}

	var retryAt *time.Time
	if d.Attempts < len(Backoff) && d.WebhookURL != nil {
		t := w.Now().Add(Backoff[d.Attempts])
		retryAt = &t
	}
	slog.Warn("webhook attempt failed", "id", d.ID, "app", d.AppName, "type", d.Type, "attempt", d.Attempts+1, "giving_up", retryAt == nil, "err", err)
	if err := w.Store.MarkAttemptFailed(ctx, d.ID, err.Error(), retryAt); err != nil {
		slog.Error("mark webhook failed", "id", d.ID, "err", err)
	}
}

func (w *Worker) send(ctx context.Context, d store.Delivery) error {
	if d.WebhookURL == nil {
		return fmt.Errorf("app has no webhook URL")
	}
	body, err := Body(d)
	if err != nil {
		return err
	}
	ts := w.Now().Unix()
	req, err := http.NewRequestWithContext(ctx, "POST", *d.WebhookURL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ledger-webhooks/1")
	req.Header.Set("Ledger-Event-Id", d.ID)
	req.Header.Set("Ledger-Event-Type", d.Type)
	req.Header.Set("Ledger-Signature", fmt.Sprintf("t=%d,v1=%s", ts, Sign(body, d.WebhookSecret, ts)))

	resp, err := w.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
}

// Body is the JSON sent for a delivery: the queued payload plus the event id.
func Body(d store.Delivery) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(d.Payload, &m); err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	id, _ := json.Marshal(d.ID)
	m["id"] = id
	return json.Marshal(m)
}

// Sign computes the v1 signature: hex HMAC-SHA256 of "<timestamp>.<body>" keyed by the app's webhook secret.
func Sign(body []byte, secret string, ts int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}
