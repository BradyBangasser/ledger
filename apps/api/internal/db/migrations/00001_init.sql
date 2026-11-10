-- +goose Up

-- An app that bills through ledger (boozasser, other projects). Everything below is scoped to one.
CREATE TABLE apps (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name           text NOT NULL UNIQUE,
    api_key_hash   text NOT NULL UNIQUE,
    webhook_url    text,
    webhook_secret text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE clients (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    app_id       uuid NOT NULL REFERENCES apps (id),
    -- The app's own id for this person, e.g. boozasser's person id.
    external_ref text NOT NULL,
    name         text NOT NULL,
    email        text,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX clients_app_external_ref ON clients (app_id, external_ref);

CREATE TYPE invoice_status AS ENUM ('open', 'paid', 'void');

CREATE TABLE invoices (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Human-facing number, shown as INV-1001. Global across apps so a Venmo note is unambiguous.
    number            integer NOT NULL UNIQUE GENERATED ALWAYS AS IDENTITY (START WITH 1001),
    app_id            uuid NOT NULL REFERENCES apps (id),
    client_id         uuid NOT NULL REFERENCES clients (id),
    -- Idempotency key from the calling app; retrying a create with the same ref returns the same invoice.
    external_ref      text,
    status            invoice_status NOT NULL DEFAULT 'open',
    currency          text NOT NULL DEFAULT 'usd',
    total_cents       integer NOT NULL,
    amount_paid_cents integer NOT NULL DEFAULT 0,
    memo              text,
    due_date          date,
    pay_token         text NOT NULL UNIQUE,
    created_at        timestamptz NOT NULL DEFAULT now(),
    paid_at           timestamptz,
    voided_at         timestamptz
);
CREATE UNIQUE INDEX invoices_app_external_ref ON invoices (app_id, external_ref) WHERE external_ref IS NOT NULL;
CREATE INDEX invoices_client ON invoices (client_id);

CREATE TABLE invoice_lines (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id        uuid NOT NULL REFERENCES invoices (id) ON DELETE CASCADE,
    position          integer NOT NULL,
    description       text NOT NULL,
    quantity          integer NOT NULL,
    unit_amount_cents integer NOT NULL,
    amount_cents      integer NOT NULL
);
CREATE INDEX invoice_lines_invoice ON invoice_lines (invoice_id);

CREATE TYPE payment_method AS ENUM ('card', 'venmo', 'cash', 'other');

CREATE TABLE payments (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id   uuid NOT NULL REFERENCES invoices (id),
    method       payment_method NOT NULL,
    amount_cents integer NOT NULL,
    -- Set for processor payments (e.g. stripe + payment intent id) so a replayed webhook can't double-count.
    provider     text,
    provider_ref text,
    note         text,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX payments_provider_ref ON payments (provider, provider_ref) WHERE provider_ref IS NOT NULL;
CREATE INDEX payments_invoice ON payments (invoice_id);

-- Raw inbound processor webhooks, kept for audit and dedupe.
CREATE TABLE provider_events (
    provider    text NOT NULL,
    event_id    text NOT NULL,
    type        text NOT NULL,
    payload     jsonb NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, event_id)
);

CREATE TYPE delivery_status AS ENUM ('pending', 'delivered', 'failed');

-- Outbound webhooks to apps (invoice.paid etc.), delivered by a retrying worker.
CREATE TABLE webhook_deliveries (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    app_id          uuid NOT NULL REFERENCES apps (id),
    type            text NOT NULL,
    payload         jsonb NOT NULL,
    status          delivery_status NOT NULL DEFAULT 'pending',
    attempts        integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    delivered_at    timestamptz
);
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (status, next_attempt_at);

-- +goose Down
DROP TABLE webhook_deliveries;
DROP TYPE delivery_status;
DROP TABLE provider_events;
DROP TABLE payments;
DROP TYPE payment_method;
DROP TABLE invoice_lines;
DROP TABLE invoices;
DROP TYPE invoice_status;
DROP TABLE clients;
DROP TABLE apps;
