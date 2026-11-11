-- +goose Up

-- Public invoice IDs are random codes (INV-7KQ4-9XWM) so they don't reveal how many invoices
-- exist, and every edit bumps the revision. `number` stays as an internal sequence.
ALTER TABLE invoices
    ADD COLUMN code     text,
    ADD COLUMN revision integer NOT NULL DEFAULT 1;

-- Backfill existing invoices with Crockford base32 codes (no I, L, O, U).
CREATE FUNCTION pg_temp.invoice_code() RETURNS text LANGUAGE sql VOLATILE AS $$
    SELECT string_agg(substr('0123456789ABCDEFGHJKMNPQRSTVWXYZ', 1 + floor(random() * 32)::int, 1), '')
    FROM generate_series(1, 8)
$$;
UPDATE invoices SET code = pg_temp.invoice_code();
ALTER TABLE invoices ALTER COLUMN code SET NOT NULL;
CREATE UNIQUE INDEX invoices_code ON invoices (code);

-- Everything that happens, for one invoice's history and the system-wide activity log.
CREATE TABLE events (
    id         bigint PRIMARY KEY GENERATED ALWAYS AS IDENTITY,
    at         timestamptz NOT NULL DEFAULT now(),
    actor_kind text NOT NULL,            -- admin | app | stripe | client | system
    actor_name text NOT NULL,
    action     text NOT NULL,            -- e.g. invoice.updated, key.revoked
    summary    text NOT NULL,
    invoice_id uuid REFERENCES invoices (id) ON DELETE SET NULL,
    client_id  uuid REFERENCES clients (id) ON DELETE SET NULL,
    app_id     uuid REFERENCES apps (id) ON DELETE SET NULL,
    data       jsonb
);
CREATE INDEX events_at ON events (id DESC);
CREATE INDEX events_invoice ON events (invoice_id, id DESC) WHERE invoice_id IS NOT NULL;
CREATE INDEX events_client ON events (client_id, id DESC) WHERE client_id IS NOT NULL;
CREATE INDEX events_app ON events (app_id, id DESC) WHERE app_id IS NOT NULL;
CREATE INDEX events_action ON events (action, id DESC);

-- +goose Down
DROP TABLE events;
DROP INDEX invoices_code;
ALTER TABLE invoices DROP COLUMN code, DROP COLUMN revision;
