-- +goose Up

-- Longer public invoice IDs: 12 characters (60 bits), shown as INV-XXXX-XXXX-XXXX.
-- Existing codes keep their first 8 characters and gain 4 more.
CREATE FUNCTION pg_temp.code_chars(n int) RETURNS text LANGUAGE sql VOLATILE AS $$
    SELECT string_agg(substr('0123456789ABCDEFGHJKMNPQRSTVWXYZ', 1 + floor(random() * 32)::int, 1), '')
    FROM generate_series(1, n)
$$;
UPDATE invoices SET code = code || pg_temp.code_chars(4) WHERE length(code) = 8;

-- Business profiles: who an invoice is from. Each invoice points at one; apps can set a default.
CREATE TABLE brands (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL,
    email        text,
    phone        text,
    website      text,
    address      text,
    logo_key     text,
    logo_type    text,
    logo_version text,
    is_default   boolean NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX brands_one_default ON brands ((true)) WHERE is_default;

ALTER TABLE apps ADD COLUMN brand_id uuid REFERENCES brands (id) ON DELETE SET NULL;
ALTER TABLE invoices ADD COLUMN brand_id uuid REFERENCES brands (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE invoices DROP COLUMN brand_id;
ALTER TABLE apps DROP COLUMN brand_id;
DROP TABLE brands;
