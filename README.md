# Inventra

**Smarter Inventory. Better Business.**

Inventra is a Rust-powered, multi-branch inventory and sales platform for small and growing businesses. It provides a reliable stock ledger, transactional sales, branch transfers and business reports.

## Current capabilities

- Branch and product management
- Product search, categories, pagination and soft deletion
- Product barcode registration with tenant-scoped uniqueness and Android POS camera scanning (EAN/UPC and common retail formats)
- Stock receiving, manager-controlled adjustments and inter-branch transfers
- Stock movement ledger for traceability and physical stocktakes with variance reconciliation
- Supplier directory, purchase orders, partial goods receiving and automatic stock updates
- POS checkout with cashier shifts, split tender, payment references and printable receipts
- Customer profiles linked to sales, purchase history and lifetime spending totals
- Partial sales returns, recorded refunds and optional stock restoration
- Expense ledger, gross/net profit summary and voided-expense controls
- CSV exports for sales, stock and expenses
- Oversell protection with transactional stock deductions
- Sales summaries, top products, branch performance, low-stock alerts and inventory valuation
- Svelte 5 dashboard
- Native desktop app for Windows, macOS and Linux (Tauri 2)
- Business registration, bearer sessions, roles and tenant-scoped data access

## Technology

- Svelte 5 + Vite dashboard in [`web/`](web/README.md)
- Rust ([axum](https://github.com/tokio-rs/axum) + [sqlx](https://github.com/launchbadge/sqlx) on Tokio) — the API in [`src/`](src/)
- PostgreSQL only; the schema lives in [`migrations/`](migrations/)
- Docker multi-stage build

Money is stored as integer cents. Sales retain the unit price and cost at the time of sale, so historical reports are not changed by later product edits.


## Desktop application

Inventra is also available as a native desktop application for Windows, macOS and Linux. The desktop client packages the Svelte dashboard with Tauri and connects to the same hosted API and tenant-scoped PostgreSQL database as the web and Android clients. It does not create a separate business database.

See [web/DESKTOP.md](web/DESKTOP.md) for installation, local development and build instructions. GitHub Actions builds operating-system-specific installers on pushes to `master`, pull requests and manual workflow runs.

## Run locally

You need [Rust](https://rustup.rs) (1.85+) and a PostgreSQL database. The quickest way to get one with the schema applied is Docker Compose:

```bash
docker compose up -d db          # PostgreSQL 16, runs migrations/*.sql on first start
cp .env.example .env             # DATABASE_URL already points at the compose database
export $(grep -v '^#' .env | xargs)
cargo run                        # API on http://localhost:8080
```

Then start the dashboard in another terminal:

```bash
cd web
npm install
npm run dev
```

Open `http://localhost:5173`. The Vite proxy forwards `/api` requests to the API on port 8080.

Run the backend checks. Unit tests need nothing; the end-to-end suite needs a PostgreSQL server where the role may `CREATE DATABASE` (each test provisions and drops its own database and applies every migration):

```bash
cargo test --lib
INVENTRA_TEST_POSTGRES_URL=postgres://inventra:inventra_dev@localhost:5432/inventra cargo test
```

The API listens on `http://localhost:8080` by default.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL connection URL |
| `ADDR` | `0.0.0.0:8080` | HTTP listen address |
| `CORS_ORIGINS` | empty | Comma-separated exact frontend origins allowed to call the API |
| `DB_MAX_OPEN_CONNS`, `DB_CONN_MAX_LIFETIME`, `DB_CONN_MAX_IDLE_TIME` | 10, 30m, 5m | Connection pool tuning (see [OPERATIONS.md](OPERATIONS.md)) |
| `PLATFORM_ADMIN_EMAILS` | empty | Emails allowed to use `/platform/*` |
| `RESEND_API_KEY`, `RESEND_FROM`, `RESET_PASSWORD_URL` | empty | Password-reset email delivery |
| `MPESA_*`, `STRIPE_*` | empty | Payment providers (see below) |
| `RUST_LOG` | `info` | Log filter |

See [`.env.example`](.env.example) for the complete list. The server refuses to start without `DATABASE_URL`.

## Run with Docker Compose

```bash
docker compose up --build -d
docker compose ps
docker compose logs -f inventra
```

Compose starts PostgreSQL (schema applied from `migrations/` on first start, data kept in the `inventra-pg` volume) and the API on `http://localhost:8080`. Stop it without deleting data with `docker compose down`; `docker compose down -v` also deletes the database volume.

## Run with Docker directly

```bash
docker build -t inventra .
docker run --rm -p 8080:8080 -e DATABASE_URL="postgres://user:pass@host:5432/inventra" inventra
```

Apply `migrations/*.sql` to the database first. The `/health` endpoint checks database connectivity and returns HTTP 503 when the database is unavailable:

```bash
curl http://localhost:8080/health
```

Send `Authorization: Bearer <token>` (from `/auth/register` or `/auth/login`) on every other request. Do not commit `.env` or share credentials in screenshots, logs or source control.

## API overview

| Area | Endpoints |
|---|---|
| Health | `GET /health` |
| Authentication | `POST /auth/register`, `POST /auth/login`, `GET /auth/me`, `POST /auth/logout`, `GET /auth/sessions`, `DELETE /auth/sessions/{sessionID}` |
| Branches | `POST/GET /branches`, `GET/PATCH /branches/{id}` |
| Products | `POST/GET /products`, `GET/PATCH/DELETE /products/{id}` |
| Stock | `GET /stock`, `POST /stock/receive`, `/stock/adjust`, `/stock/transfer`, `GET /stock/movements`, `/stocktakes` |
| Purchasing | `/suppliers`, `/purchase-orders`, submit, receive and cancel actions |
| Customers | `/customers`, `/customers/{id}/sales` |
| Sales / POS | `POST/GET /sales`, `GET /sales/{id}`, `POST /sales/{id}/void`, `POST/GET /sales/{id}/returns`, POS shift routes |
| Finance | `/expenses`, `/reports/financial-summary` |
| Reports / exports | Existing sales, product, branch and stock reports; `/exports/sales.csv`, `/exports/stock.csv`, `/exports/expenses.csv` |

List endpoints support `limit` and `offset`. Date filters accept RFC 3339 timestamps or `YYYY-MM-DD`; a date-only `date_to` includes the full day. JSON errors use the shape `{"error":"..."}`.

## Authentication and tenant isolation

Registration creates a business tenant, an owner membership and a bearer session in one database transaction. Passwords are stored as salted PBKDF2-HMAC-SHA256 hashes; session tokens are random values and only their SHA-256 hashes are stored in the selected database. Sessions expire after 30 days.

Inventory endpoints accept the bearer token returned by registration or login. The authenticated membership determines the tenant used for branch, product, stock, sale and report queries. Owner and manager memberships can manage branches and products. Staff memberships can receive stock and process sales; owners and managers control supplier purchasing, stock adjustments and transfers, stocktake application, customer administration, expenses and returns. Read access is available to all authenticated roles. Login attempts are rate-limited per client IP.

Inventra expects the committed SQL migrations in `migrations/` to have been applied before the API starts. Cross-tenant reads and writes are constrained by tenant IDs, including transaction paths and reporting joins.

**Catalog uniqueness:** PostgreSQL enforces branch-code and product-SKU uniqueness per tenant.

**Payments:** POS supports Safaricom Daraja STK Push and Stripe Checkout through server-side integrations. M-Pesa callbacks and Stripe-signed webhooks are verified before a provider payment intent can be attached to a sale. These integrations remain disabled until the required provider credentials and public callback/webhook URLs are configured in the backend environment. Never add provider secrets to the frontend.

**Offline POS:** the dashboard caches its application shell and stores checkout submissions in IndexedDB when the network is unavailable. Reconnect sync uses tenant-scoped idempotency keys so retries do not create duplicate sales. Offline orders remain explicitly pending until the API accepts them; they can still be rejected if stock has changed or the cashier shift is no longer open. An offline device cannot confirm a remote payment, so complete M-Pesa/card payments online before syncing a sale.

Multi-currency support is not implemented.

The legacy API key remains available for the original default tenant during migration. Keep `DATABASE_URL` server-side only; never place a database password or privileged connection string in the Svelte frontend. Treat it as a powerful administrator credential; do not distribute it to normal business users. Use HTTPS outside local development and never expose an instance with an empty API key.



### Optional payment provider configuration

Set these values in Render's environment settings. Do not paste credentials into GitHub, the frontend, or chat.

| Variable | Purpose |
|---|---|
| `MPESA_ENV` | `sandbox` (default) or `production` |
| `MPESA_CONSUMER_KEY`, `MPESA_CONSUMER_SECRET` | Safaricom Daraja app credentials |
| `MPESA_SHORTCODE`, `MPESA_PASSKEY` | Paybill/till shortcode and STK passkey |
| `MPESA_TRANSACTION_TYPE` | `CustomerPayBillOnline` (PayBill) or `CustomerBuyGoodsOnline` (Till) |
| `MPESA_CALLBACK_BASE_URL` | Public HTTPS backend origin, e.g. `https://inventra-api-ik25.onrender.com` |
| `MPESA_CALLBACK_TOKEN` | Long random secret path segment for the Daraja callback |
| `STRIPE_SECRET_KEY` | Stripe secret API key |
| `STRIPE_WEBHOOK_SECRET` | Signing secret for the `checkout.session.completed` webhook |
| `STRIPE_SUCCESS_URL`, `STRIPE_CANCEL_URL` | HTTPS URLs in the dashboard for checkout return/cancel |

Register the Daraja callback as `{MPESA_CALLBACK_BASE_URL}/payments/mpesa/callback/{MPESA_CALLBACK_TOKEN}`. Register the Stripe webhook at `{API_BASE}/payments/stripe/webhook` for `checkout.session.completed`. Provider payments are only usable for POS sales after their server-side callback/webhook confirms payment and the cashier checks the payment status.

## Operations

See [OPERATIONS.md](OPERATIONS.md) for the scheduled encrypted PostgreSQL backup workflow, restore test procedure, health monitoring and session security details. Configure the required GitHub Actions secrets before expecting scheduled backups to run successfully.

## Quality checks

GitHub Actions runs race-enabled tests and a compile check on pushes and pull requests. HTTP responses include baseline security headers.
