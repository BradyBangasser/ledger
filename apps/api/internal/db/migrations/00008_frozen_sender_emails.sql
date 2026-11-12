-- +goose Up

-- Invoices keep the sender details (name, contact, logo) they were issued with, so editing a
-- business profile later doesn't change invoices already sent. Refreshed only on request.
ALTER TABLE invoices ADD COLUMN sender jsonb;
UPDATE invoices i SET sender = jsonb_build_object(
        'name', b.name, 'email', b.email, 'phone', b.phone, 'website', b.website,
        'address', b.address, 'logo_key', b.logo_key)
FROM brands b
WHERE b.id = coalesce(i.brand_id, (SELECT id FROM brands WHERE is_default));

-- Invoice emails sent by ledger, with open and click tracking.
CREATE TABLE invoice_emails (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id      uuid NOT NULL REFERENCES invoices (id) ON DELETE CASCADE,
    to_address      text NOT NULL,
    subject         text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    sent_at         timestamptz,
    error           text,
    open_count      integer NOT NULL DEFAULT 0,
    first_opened_at timestamptz,
    last_opened_at  timestamptz,
    click_count     integer NOT NULL DEFAULT 0,
    first_clicked_at timestamptz
);
CREATE INDEX invoice_emails_invoice ON invoice_emails (invoice_id, created_at DESC);

-- +goose Down
DROP TABLE invoice_emails;
ALTER TABLE invoices DROP COLUMN sender;
