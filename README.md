# Ledger

Invoicing and payments for my other apps. An app creates clients and invoices over an API,
clients pay by card (Stripe Checkout) or Venmo on a hosted pay page, and the app is told
via signed webhooks. An admin UI manages apps, API keys, clients, invoices, payments and
webhook deliveries.

- **Building an app against ledger?** Read [docs/API.md](docs/API.md).
- **Running ledger?** Read on.

## Quick start

Requires Go 1.27+ and Docker or Podman.

```sh
cp .env.example .env       # then set ADMIN_PASSWORD and SESSION_SECRET
make db-up                 # Postgres on localhost:5433
make dev                   # applies migrations, serves on :8787
```

Open <http://localhost:8787/admin>, sign in, create an app and give it an API key.

## Configuration

Settings come from environment variables. `make dev` and `make test` load `.env`.

| Variable | Default | |
|---|---|---|
| `DATABASE_URL` | `postgres://ledger:ledger@localhost:5433/ledger` | |
| `PORT` | `8787` | |
| `PUBLIC_URL` | `http://localhost:8787` | Base for pay links and Stripe redirects. An `https://` value also makes admin cookies Secure. |
| `BUSINESS_NAME` | `Ledger` | Seeds the default business profile on first run (then edit it under Settings). Quote it in `.env` if it has spaces. |
| `ADMIN_PASSWORD` | — | Admin UI is disabled when blank |
| `SESSION_SECRET` | random per start | Signs admin sessions. Set it, or every restart signs you out. `openssl rand -base64 32` |
| `STRIPE_SECRET_KEY` | — | Cards are on only when both Stripe values are set |
| `STRIPE_WEBHOOK_SECRET` | — | From the Stripe webhook endpoint, or from `stripe listen` |
| `VENMO_HANDLE` | — | Venmo username for prefilled pay links. Blank hides Venmo. |
| `BUSINESS_EMAIL` | — | Seeds the default profile's contact email on first run |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD` | —, `587` | Send invoice emails from ledger, with open and click tracking. Blank uses `mailto:` links instead. |
| `MAIL_FROM` | — | The address invoice emails come from, e.g. `invoices@bangasser.dev`. Replies go to the profile's email. |
| `FILES_DIR` | `data/files` | Where uploaded client files and the logo are stored. Back it up with the database. |

### Stripe

In the Stripe dashboard, add a webhook endpoint at `$PUBLIC_URL/webhooks/stripe` for
`checkout.session.completed` and `checkout.session.async_payment_succeeded`, then put its
signing secret in `STRIPE_WEBHOOK_SECRET`. For local development:

```sh
stripe listen --forward-to localhost:8787/webhooks/stripe   # prints the whsec_ to use
```

## Development

```sh
make test    # unit + integration tests; each test gets a throwaway database on the dev Postgres
make vet
make build   # bin/ledger
```

Migrations live in `apps/api/internal/db/migrations` (goose SQL files). They're embedded in
the binary and applied on startup. Add a new numbered file; never edit one that has
already been applied.

### Layout

```
apps/api/
  cmd/ledger/          main: config, DB, migrations, HTTP server, webhook worker
  internal/
    config/            environment settings
    db/                connection pool, embedded migrations
    store/             all SQL: apps, keys, clients, invoices, payments, webhook queue
    api/               /v1 JSON API and API-key auth
    admin/             /admin UI (server-rendered templates)
    pay/               /pay/{token} page, Stripe Checkout, /webhooks/stripe
    stripe/            minimal Stripe client (Checkout Sessions, webhook signatures)
    webhook/           outbound webhook worker
    apikey/, money/    key generation and scopes; dollar parsing and formatting
    testdb/            per-test databases
```

## How money is tracked

- Invoices are `open` until payments cover the total, then `paid`. Void is only allowed
  before any payment.
- Card payments arrive through the Stripe webhook and are recorded at most once per
  payment intent. Venmo, cash and other payments are recorded by hand (admin UI) or by the
  app (API).
- A card payment that lands on a void or already-paid invoice is still recorded, and the
  admin UI shows **Refund due**. Refunds are done in Stripe.
- Every change queues webhook events in the same transaction that makes the change, so
  an app is never told about something that didn't happen.
