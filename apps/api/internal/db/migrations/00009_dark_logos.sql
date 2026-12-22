-- +goose Up

-- Optional logo for dark mode. Invoices show it on screen in dark mode; print always uses the
-- regular logo. Frozen invoice senders carry it as logo_dark_key.
ALTER TABLE brands ADD COLUMN logo_dark_key text, ADD COLUMN logo_dark_type text;

-- +goose Down
ALTER TABLE brands DROP COLUMN logo_dark_key, DROP COLUMN logo_dark_type;
