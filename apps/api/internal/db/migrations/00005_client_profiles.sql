-- +goose Up

-- Fuller client records: people and businesses, with contact details and notes.
ALTER TABLE clients
    ADD COLUMN kind     text NOT NULL DEFAULT 'person' CHECK (kind IN ('person', 'business')),
    ADD COLUMN phone    text,
    ADD COLUMN birthday date,
    ADD COLUMN address  text,
    ADD COLUMN website  text,
    ADD COLUMN notes    text;

-- How two clients are connected. label is what related_id is to client_id ("Employer"),
-- reverse_label is what client_id is to related_id ("Employee").
CREATE TABLE client_relations (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id     uuid NOT NULL REFERENCES clients (id) ON DELETE CASCADE,
    related_id    uuid NOT NULL REFERENCES clients (id) ON DELETE CASCADE,
    label         text NOT NULL,
    reverse_label text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (client_id <> related_id)
);
-- One relation per pair, whichever side it was added from.
CREATE UNIQUE INDEX client_relations_pair ON client_relations (least(client_id, related_id), greatest(client_id, related_id));
CREATE INDEX client_relations_related ON client_relations (related_id);

-- Uploaded files. The bytes live in the file store (disk now, S3 later) under storage_key.
CREATE TABLE client_files (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id    uuid NOT NULL REFERENCES clients (id) ON DELETE CASCADE,
    filename     text NOT NULL,
    content_type text NOT NULL,
    size_bytes   bigint NOT NULL,
    storage_key  text NOT NULL UNIQUE,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX client_files_client ON client_files (client_id, created_at);

-- Small key/value settings managed in the admin UI (e.g. the logo).
CREATE TABLE settings (
    key        text PRIMARY KEY,
    value      jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- A credit settles part or all of an invoice without the client paying.
ALTER TYPE payment_method ADD VALUE 'credit';

-- +goose Down
DROP TABLE settings;
DROP TABLE client_files;
DROP TABLE client_relations;
ALTER TABLE clients DROP COLUMN kind, DROP COLUMN phone, DROP COLUMN birthday,
    DROP COLUMN address, DROP COLUMN website, DROP COLUMN notes;
-- Postgres can't drop an enum value; 'credit' stays in payment_method.
