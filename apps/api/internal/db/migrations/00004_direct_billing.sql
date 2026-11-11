-- +goose Up

-- Direct clients and invoices belong to no app: they're created by hand in the admin UI.
ALTER TABLE clients ALTER COLUMN app_id DROP NOT NULL;
ALTER TABLE invoices ALTER COLUMN app_id DROP NOT NULL;

-- One direct client per email address, so billing the same email again reuses the client.
CREATE UNIQUE INDEX clients_direct_email ON clients (lower(email)) WHERE app_id IS NULL AND email IS NOT NULL;

-- +goose Down
DROP INDEX clients_direct_email;
ALTER TABLE invoices ALTER COLUMN app_id SET NOT NULL;
ALTER TABLE clients ALTER COLUMN app_id SET NOT NULL;
