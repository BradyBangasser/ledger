# Ledger API

Ledger handles invoicing and payments for other apps. An app creates **clients** and
**invoices** over this API, sends each client the invoice's `pay_url`, and is told about
payments via **webhooks**. Clients pay by card (Stripe Checkout) or Venmo on ledger's
hosted pay page.

- [Authentication](#authentication)
- [Errors](#errors)
- [Clients](#clients)
- [Invoices](#invoices)
- [Payments](#payments)
- [Webhooks](#webhooks)
- [Typical integration](#typical-integration)

All amounts are integers in **cents**. All timestamps are RFC 3339 in UTC. Only `usd` is
supported.

## Authentication

Create an API key for your app in the admin UI (**Apps → your app → New API key**). The key
is shown once. Send it on every request:

```
Authorization: Bearer ldg_...
```

Each key has **scopes**. A request missing the needed scope gets `403 insufficient_scope`.

| Scope | Allows |
|---|---|
| `clients:read` | `GET /v1/clients`, `GET /v1/clients/{ref}` |
| `clients:write` | `PUT /v1/clients/{ref}` |
| `invoices:read` | `GET /v1/invoices`, `GET /v1/invoices/{id}`, `GET /v1/brands` |
| `invoices:write` | `POST /v1/invoices`, `PATCH /v1/invoices/{id}`, `POST /v1/invoices/{id}/void` |
| `payments:write` | `POST /v1/invoices/{id}/payments` |

Keys can expire and can be revoked. Check a key with:

```http
GET /v1/me
```
```json
{
  "app": { "id": "3f0c…", "name": "boozasser" },
  "key": { "id": "9a1e…", "name": "production" },
  "scopes": ["clients:write", "invoices:read", "invoices:write"],
  "expires_at": "2027-02-08T23:59:59Z"
}
```

An app only ever sees its own clients and invoices. Another app's ids return `404`.

## Errors

Errors are JSON with a machine-readable `error` and a human-readable `message`:

```json
{ "error": "invalid_request", "message": "line 2 needs a description", "field": "lines[1].description" }
```

| Status | `error` | Meaning |
|---|---|---|
| 400 | `invalid_json` | Body isn't valid JSON, or has a field this endpoint doesn't accept |
| 401 | `missing_api_key`, `invalid_api_key`, `api_key_expired`, `api_key_revoked`, `app_disabled` | Fix the key; retrying won't help |
| 403 | `insufficient_scope` | Includes `required_scope` |
| 404 | `not_found` | |
| 409 | `invalid_state` | Valid request, but not allowed right now (e.g. paying a void invoice) |
| 422 | `invalid_request` | Includes `field` |
| 500 | `internal_error` | Safe to retry |

## Lists

List endpoints return newest first:

```json
{ "data": [ … ], "has_more": true }
```

Pass `limit` (1–100, default 50). To get the next page, pass `starting_after` set to the
`id` of the last item you received.

## Clients

A client is a person your app bills. You identify clients by **your own id** for them
(`external_ref`), so you never need to store ledger's ids.

### The client object

```json
{
  "id": "5b7d…",
  "external_ref": "person-42",
  "name": "Sam Smith",
  "email": "sam@example.com",
  "balance_cents": 3450,
  "created_at": "2026-11-10T18:02:11Z"
}
```

`balance_cents` is what the client still owes across their open invoices.

### Create or update a client

```http
PUT /v1/clients/{external_ref}
```
```json
{ "name": "Sam Smith", "email": "sam@example.com" }
```

Returns `201` if the client was created or `200` if it was updated. This is a full
replace: leaving out `email` clears it. If `email` is set, Stripe Checkout prefills it.

| Field | |
|---|---|
| `name` | Required, up to 200 characters |
| `email` | Optional |

### Get a client

```http
GET /v1/clients/{external_ref}
```

### List clients

```http
GET /v1/clients?q=smith&limit=50&starting_after={id}
```

`q` searches name, email and `external_ref`.

## Invoices

### The invoice object

```json
{
  "id": "c1d2…",
  "number": 1001,
  "code": "7KQ49XWM2HD4",
  "label": "INV-7KQ4-9XWM-2HD4",
  "revision": 1,
  "client": { "id": "5b7d…", "external_ref": "person-42", "name": "Sam Smith", "email": "sam@example.com" },
  "brand": { "id": "a91c…", "name": "Boozasser Brew Club", "email": "club@boozasser.dev", "phone": null,
             "website": "https://boozasser.dev", "address": null, "logo_url": "https://invoices.bangasser.dev/branding/a91c…/logo?v=…", "is_default": false },
  "external_ref": "order-881",
  "status": "open",
  "currency": "usd",
  "total_cents": 6000,
  "amount_paid_cents": 2500,
  "amount_due_cents": 3500,
  "memo": "October dues",
  "due_date": "2026-12-01",
  "created_at": "2026-11-10T18:05:42Z",
  "paid_at": null,
  "voided_at": null,
  "pay_url": "https://ledger.example.com/pay/3uqZ-Md6YMRkEnpb…",
  "lines": [
    { "description": "Dues", "quantity": 1, "unit_amount_cents": 5000, "amount_cents": 5000 },
    { "description": "Pint glass", "quantity": 2, "unit_amount_cents": 750, "amount_cents": 1500 },
    { "description": "Member discount", "quantity": 1, "unit_amount_cents": -500, "amount_cents": -500 }
  ],
  "payments": [
    { "id": "e4f5…", "invoice_id": "c1d2…", "method": "venmo", "amount_cents": 2500,
      "external_ref": "venmo-abc", "provider": null, "provider_ref": null, "note": "@sam",
      "created_at": "2026-11-10T18:20:00Z" }
  ]
}
```

| Field | |
|---|---|
| `status` | `open` → `paid` once payments and credits cover the total, or `open` → `void`. Paid and void are final. Open invoices can be edited in the admin UI, which sends `invoice.updated`. |
| `amount_due_cents` | `total_cents − amount_paid_cents` while open; `0` once paid or void |
| `label` | The invoice ID to show people, e.g. `INV-7KQ4-9XWM-2HD4`. Built from a random `code` so it doesn't reveal how many invoices exist; unique across all apps. It's also what clients put in their Venmo note. `number` is an internal sequence; don't show it. |
| `revision` | Starts at 1 and goes up every time the invoice is edited. |
| `brand` | Who the invoice is from: the name, contact details and logo shown on it. These are **frozen when the invoice is created**, so later edits to the profile don't change invoices already sent. See [Business profiles](#business-profiles). |
| `pay_url` | Ledger's hosted pay page. Send it to the client. It is secret: anyone with the link can see the invoice. |
| `lines`, `payments` | Left out of list responses, and when empty |

### Create an invoice

```http
POST /v1/invoices
```
```json
{
  "client_ref": "person-42",
  "external_ref": "order-881",
  "memo": "October dues",
  "due_date": "2026-12-01",
  "lines": [
    { "description": "Dues", "quantity": 1, "unit_amount_cents": 5000 },
    { "description": "Member discount", "quantity": 1, "unit_amount_cents": -500 }
  ]
}
```

| Field | |
|---|---|
| `client_ref` | Required. The client's `external_ref`. Create the client first with `PUT /v1/clients/{ref}`. |
| `brand_id` | Optional. Which business profile the invoice is from. Defaults to your app's profile (set in the admin UI), then the default profile. |
| `lines` | Required. 1–100 lines. `quantity` is 1–100000. `unit_amount_cents` may be negative (discounts), but the total must be more than zero. |
| `external_ref` | Optional, but recommended. Your id for this invoice (e.g. an order id). It doubles as an idempotency key; see below. |
| `memo` | Optional, up to 2000 characters. Shown to the client. |
| `due_date` | Optional, `YYYY-MM-DD`. Past-due open invoices show as overdue. |
| `currency` | Optional. Only `usd`. |

Returns `201` with the invoice.

**Idempotency:** if your app already has an invoice with this `external_ref`, ledger
returns that invoice with `200` and creates nothing. So it's safe to retry a create after a
timeout. Ledger doesn't compare the request body against the existing invoice.

### Get an invoice

```http
GET /v1/invoices/{id}
```

### List invoices

```http
GET /v1/invoices?status=open&client_ref=person-42&external_ref=order-881
```

All filters are optional. `status` is `open`, `paid` or `void`.

### Update an invoice

```http
PATCH /v1/invoices/{id}
```
```json
{
  "lines": [{ "description": "Dues", "quantity": 2, "unit_amount_cents": 4500 }],
  "if_revision": 1
}
```

Changes an **open** invoice. Fields you leave out stay as they are. `memo` and `due_date`
can be cleared with `null`. `lines`, when present, replaces every line. Each edit bumps
`revision` and sends an `invoice.updated` webhook.

| Field | |
|---|---|
| `lines` | Same rules as on create. The new total can't be less than what's already been paid; if it equals it, the invoice becomes `paid`. |
| `memo`, `due_date` | As on create, or `null` to clear |
| `brand_id` | Switch the business profile (copies its current details onto the invoice) |
| `refresh_sender` | `true` to re-copy the current profile's details, e.g. after you changed your address |
| `if_revision` | Optional. The edit fails with `409` unless the invoice is still at this revision, so you don't overwrite a change made in the admin UI. |

Paid and void invoices return `409`.

### Void an invoice

```http
POST /v1/invoices/{id}/void
```

Only an open invoice with **no payments** can be voided. Otherwise you get `409`. Voiding
an already-void invoice returns it unchanged. Once void, the pay link shows the invoice as
canceled.

## Business profiles

Profiles are managed in the admin UI (**Settings**). List them to find an id for `brand_id`:

```http
GET /v1/brands
```

Needs `invoices:read`. Returns `{ "data": [brand, …], "has_more": false }`, default first.
An invoice keeps the profile, and that profile's details, it was created with, even if your
app's default or the profile itself changes later. `PATCH` with `brand_id` or
`refresh_sender: true` to update them.

## Payments

Card payments made on the pay page are recorded automatically. Use this endpoint for
money you collected another way, such as cash or a Venmo payment you've matched up.

```http
POST /v1/invoices/{id}/payments
```
```json
{ "method": "venmo", "amount_cents": 2500, "note": "@sam", "external_ref": "venmo-abc" }
```

| Field | |
|---|---|
| `method` | `cash`, `venmo` or `other`. (`card` is reserved for Stripe.) |
| `amount_cents` | More than zero, and no more than the invoice's `amount_due_cents` |
| `note` | Optional, up to 1000 characters |
| `external_ref` | Optional idempotency key, unique per invoice. A retry with the same value returns the original payment with `200`. |

Payments you read back can also have `method` `card` (from Stripe) or `credit`, which means
the admin settled part of the invoice without the client paying. A credit counts toward
`amount_paid_cents`, and its `note` holds the reason.

Returns `201` with `{ "payment": {…}, "invoice": {…} }`. Partial payments are fine. The
invoice becomes `paid` when the total is covered. Paying a void or fully paid invoice
returns `409`.

## Webhooks

Set your app's **webhook URL** in the admin UI. Ledger `POST`s an event there whenever
something happens to one of your invoices.

### Events

| `type` | `data` | When |
|---|---|---|
| `invoice.created` | `{ invoice }` | An invoice was created (via the API or admin UI) |
| `payment.created` | `{ payment, invoice }` | Any payment was recorded: card, Venmo, cash, other, or a credit applied in the admin UI |
| `invoice.paid` | `{ invoice }` | Payments now cover the total |
| `invoice.updated` | `{ invoice }` | The invoice's lines, notes or due date were edited, in the admin UI or with `PATCH` |
| `invoice.voided` | `{ invoice }` | The invoice was voided |
| `ping` | `{ app }` | You clicked **Send test event** in the admin UI |

```json
{
  "id": "0d8c…",
  "type": "invoice.paid",
  "created_at": "2026-11-10T18:21:38Z",
  "data": { "invoice": { …invoice object… } }
}
```

### Verifying signatures

Every request includes these headers:

```
Ledger-Event-Id: 0d8c…
Ledger-Event-Type: invoice.paid
Ledger-Signature: t=1794334898,v1=5257a869e7ecebeda32affa62cdca3fa51cad7e77a0e56ff536d0ce8e108d8bd
```

`v1` is the hex HMAC-SHA256 of `<t>.<raw request body>`, keyed by your app's **webhook
signing secret** (`whsec_…`, shown on the app page in the admin UI). Always verify against
the **raw** body, before parsing it, and reject old timestamps:

```ts
import { createHmac, timingSafeEqual } from "node:crypto";

export function verifyLedgerWebhook(rawBody: string, header: string, secret: string, toleranceSec = 300): boolean {
  const parts = Object.fromEntries(header.split(",").map((p) => p.split("=", 2)));
  const t = Number(parts.t);
  if (!t || Math.abs(Date.now() / 1000 - t) > toleranceSec) return false;
  const expected = createHmac("sha256", secret).update(`${t}.${rawBody}`).digest("hex");
  const given = Buffer.from(parts.v1 ?? "", "hex");
  return given.length === 32 && timingSafeEqual(given, Buffer.from(expected, "hex"));
}
```

```go
func verifyLedgerWebhook(body []byte, header, secret string) bool {
	var t, v1 string
	for _, p := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(p, "=")
		switch k {
		case "t":
			t = v
		case "v1":
			v1 = v
		}
	}
	ts, err := strconv.ParseInt(t, 10, 64)
	if err != nil || math.Abs(time.Since(time.Unix(ts, 0)).Seconds()) > 300 {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "."))
	m.Write(body)
	return hmac.Equal([]byte(v1), []byte(hex.EncodeToString(m.Sum(nil))))
}
```

The secret can be rotated in the admin UI. Requests are signed with the new secret right
away, so update your app's copy as soon as you rotate it.

### Delivery rules

- **Respond with any 2xx within 10 seconds.** Do slow work after you respond. Redirects
  aren't followed and count as failures.
- **Retries:** after a failure ledger tries again after 30s, 2m, 10m, 30m, 1h, 2h, 4h, 8h,
  12h, 12h and 12h (about 2.5 days in all), then gives up. Failed deliveries can be resent
  from the admin UI.
- **Duplicates happen.** Dedupe on `Ledger-Event-Id`.
- **Order isn't guaranteed.** Each event carries the invoice as it was when the event
  happened. Use `status` and `amount_paid_cents` to decide what to do, rather than the
  order events arrive in. When in doubt, `GET /v1/invoices/{id}` returns the current state.

## Typical integration

1. **Add a client** when a person joins your app:
   `PUT /v1/clients/person-42 {"name": "Sam", "email": "sam@example.com"}`.
2. **Bill them:** `POST /v1/invoices` with `client_ref` and `external_ref` (your order or
   period id), then show or send the returned `pay_url`.
3. **Handle webhooks:** on `invoice.paid`, mark the thing paid in your app. Find it by
   `data.invoice.external_ref`.
4. **Venmo:** the pay page links to Venmo with the amount and `INV-7KQ4-9XWM-2HD4` prefilled in the
   note. Venmo can't tell ledger about the payment, so record it in the admin UI or with
   `POST /v1/invoices/{id}/payments` once you see it arrive.
5. **Cancel:** if the charge no longer applies, `POST /v1/invoices/{id}/void`.

A card payment can arrive after an invoice was voided or paid another way, for example
if someone kept the pay page open. Ledger still records it, because the money has already
moved, and the admin UI flags the invoice as **Refund due**.
