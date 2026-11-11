package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryFailed    DeliveryStatus = "failed"
)

type Delivery struct {
	ID            string
	AppID         string
	AppName       string
	Type          string
	Payload       json.RawMessage
	Status        DeliveryStatus
	Attempts      int
	NextAttemptAt time.Time
	LastError     *string
	CreatedAt     time.Time
	DeliveredAt   *time.Time

	// Current app settings, read when the delivery is claimed.
	WebhookURL    *string
	WebhookSecret string
}

const deliverySelect = `
	SELECT d.id, d.app_id, a.name, d.type, d.payload, d.status::text, d.attempts, d.next_attempt_at,
	       d.last_error, d.created_at, d.delivered_at, a.webhook_url, a.webhook_secret
	FROM webhook_deliveries d JOIN apps a ON a.id = d.app_id`

func scanDelivery(row interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	err := row.Scan(&d.ID, &d.AppID, &d.AppName, &d.Type, &d.Payload, &d.Status, &d.Attempts, &d.NextAttemptAt,
		&d.LastError, &d.CreatedAt, &d.DeliveredAt, &d.WebhookURL, &d.WebhookSecret)
	return d, mapErr(err)
}

// ClaimDeliveries leases up to limit due deliveries by pushing their next attempt out by lease.
// If the worker dies mid-send, the lease runs out and the delivery is picked up again.
func (s *Store) ClaimDeliveries(ctx context.Context, limit int, lease time.Duration) ([]Delivery, error) {
	rows, err := s.pool.Query(ctx, `
		WITH claimed AS (
			UPDATE webhook_deliveries SET next_attempt_at = now() + make_interval(secs => $2)
			WHERE id IN (
				SELECT id FROM webhook_deliveries
				WHERE status = 'pending' AND next_attempt_at <= now()
				ORDER BY next_attempt_at
				LIMIT $1
				FOR UPDATE SKIP LOCKED)
			RETURNING *)
		SELECT d.id, d.app_id, a.name, d.type, d.payload, d.status::text, d.attempts, d.next_attempt_at,
		       d.last_error, d.created_at, d.delivered_at, a.webhook_url, a.webhook_secret
		FROM claimed d JOIN apps a ON a.id = d.app_id
		ORDER BY d.created_at`, limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) { return scanDelivery(r) })
}

func (s *Store) MarkDelivered(ctx context.Context, id string) error {
	return s.execOne(ctx, id, `
		UPDATE webhook_deliveries
		SET status = 'delivered', attempts = attempts + 1, delivered_at = now(), last_error = NULL
		WHERE id = $1`)
}

// MarkAttemptFailed records a failed attempt. A nil retryAt gives up and marks the delivery failed.
func (s *Store) MarkAttemptFailed(ctx context.Context, id, errMsg string, retryAt *time.Time) error {
	if retryAt == nil {
		var appID, typ string
		if err := s.pool.QueryRow(ctx, `SELECT app_id, type FROM webhook_deliveries WHERE id = $1`, id).Scan(&appID, &typ); err == nil {
			_ = logEvent(ctx, s.pool, logEntry{Action: "webhook.failed", Summary: fmt.Sprintf("Gave up delivering %s: %s", typ, errMsg), AppID: appID})
		}
	}
	return s.execOne(ctx, id, `
		UPDATE webhook_deliveries
		SET attempts = attempts + 1, last_error = $2,
		    status = CASE WHEN $3::timestamptz IS NULL THEN 'failed'::delivery_status ELSE 'pending' END,
		    next_attempt_at = coalesce($3, next_attempt_at)
		WHERE id = $1`, errMsg, retryAt)
}

// RetryDelivery queues a delivery to be sent again right away with a fresh retry budget.
func (s *Store) RetryDelivery(ctx context.Context, id string) error {
	return s.execOne(ctx, id, `
		UPDATE webhook_deliveries
		SET status = 'pending', attempts = 0, next_attempt_at = now(), delivered_at = NULL
		WHERE id = $1`)
}

// EnqueueTest queues a "ping" event so you can check an app's webhook endpoint.
func (s *Store) EnqueueTest(ctx context.Context, appID string) error {
	app, err := s.GetApp(ctx, appID)
	if err != nil {
		return err
	}
	if app.WebhookURL == nil {
		return &StateError{"this app has no webhook URL"}
	}
	return enqueue(ctx, s.pool, appID, "ping", map[string]any{"app": map[string]string{"id": app.ID, "name": app.Name}})
}

func (s *Store) GetDelivery(ctx context.Context, id string) (Delivery, error) {
	if !validID(id) {
		return Delivery{}, ErrNotFound
	}
	return scanDelivery(s.pool.QueryRow(ctx, deliverySelect+` WHERE d.id = $1`, id))
}

type DeliveryFilter struct {
	AppID         string
	Status        string
	StartingAfter string
	Limit         int
}

func (s *Store) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, bool, error) {
	var w where
	if f.AppID != "" {
		if !validID(f.AppID) {
			return nil, false, nil
		}
		w.add("d.app_id = ?", f.AppID)
	}
	switch DeliveryStatus(f.Status) {
	case "":
	case DeliveryPending, DeliveryDelivered, DeliveryFailed:
		w.add("d.status = ?::delivery_status", f.Status)
	default:
		return nil, false, invalid("status", "status must be pending, delivered or failed")
	}
	if f.StartingAfter != "" {
		if !validID(f.StartingAfter) {
			return nil, false, invalid("starting_after", "starting_after is not a valid id")
		}
		w.add("(d.created_at, d.id) < (SELECT created_at, id FROM webhook_deliveries WHERE id = ?)", f.StartingAfter)
	}
	limit := clampLimit(f.Limit)
	rows, err := s.pool.Query(ctx, deliverySelect+w.sql()+fmt.Sprintf(" ORDER BY d.created_at DESC, d.id DESC LIMIT %d", limit+1), w.args...)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Delivery, error) { return scanDelivery(r) })
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// FailedDeliveryCounts returns the number of failed deliveries per app id.
func (s *Store) FailedDeliveryCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT app_id, count(*) FROM webhook_deliveries WHERE status = 'failed' GROUP BY app_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// FailedDeliveryTotal is the number of deliveries that gave up, across all apps.
func (s *Store) FailedDeliveryTotal(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE status = 'failed'`).Scan(&n)
	return n, err
}
