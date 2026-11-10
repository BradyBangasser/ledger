-- +goose Up

-- Idempotency key for manually recorded payments: retrying with the same ref returns the same payment.
ALTER TABLE payments ADD COLUMN external_ref text;
CREATE UNIQUE INDEX payments_invoice_external_ref ON payments (invoice_id, external_ref) WHERE external_ref IS NOT NULL;

-- +goose Down
DROP INDEX payments_invoice_external_ref;
ALTER TABLE payments DROP COLUMN external_ref;
