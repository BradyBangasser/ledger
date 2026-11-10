-- +goose Up

-- An app can hold several keys, each with its own scopes and optional expiry.
CREATE TABLE api_keys (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    app_id       uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    name         text NOT NULL,
    -- Leading characters of the key, safe to display so you can tell keys apart.
    prefix       text NOT NULL,
    key_hash     text NOT NULL UNIQUE,
    scopes       text[] NOT NULL,
    expires_at   timestamptz,
    revoked_at   timestamptz,
    last_used_at timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX api_keys_app ON api_keys (app_id);

ALTER TABLE apps DROP COLUMN api_key_hash;
-- A disabled app's keys all stop working until it is re-enabled.
ALTER TABLE apps ADD COLUMN disabled_at timestamptz;

-- +goose Down
ALTER TABLE apps DROP COLUMN disabled_at;
ALTER TABLE apps ADD COLUMN api_key_hash text UNIQUE;
DROP TABLE api_keys;
