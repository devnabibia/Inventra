# Inventra

**Smarter Inventory. Better Business.**

Inventra is a Go-based, multi-branch inventory and sales platform for small and growing businesses. It provides a reliable stock ledger, transactional sales, branch transfers and business reports.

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
- Go (version declared in [go.mod](go.mod))
- `net/http` with method-aware routing
- SQLite for local development and PostgreSQL for hosted deployments (`github.com/lib/pq`)
- Docker multi-stage build

Money is stored as integer cents. Sales retain the unit price and cost at the time of sale, so historical reports are not changed by later product edits.


## Desktop application

Inventra is also available as a native desktop application for Windows, macOS and Linux. The desktop client packages the Svelte dashboard with Tauri and connects to the same hosted Go API and tenant-scoped PostgreSQL database as the web and Android clients. It does not create a separate business database.

See [web/DESKTOP.md](web/DESKTOP.md) for installation, local development and build instructions. GitHub Actions builds operating-system-specific installers on pushes to `master`, pull requests and manual workflow runs.

## Run locally

Start the API in one terminal and the dashboard in another:

```bash
go run .
cd web
npm install
npm run dev
```

Open `http://localhost:5173`. The Vite proxy forwards `/api` requests to the Go API on port 8080.

Run backend checks:

```bash
go mod download
go test -race ./...
go run .
```

The API listens on `http://localhost:8080` by default.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `ADDR` | `:8080` | HTTP listen address |
| `DATABASE_URL` | empty | Optional PostgreSQL connection URL; when set, PostgreSQL replaces SQLite |
| `DB_PATH` | `inventory.db` | SQLite database path when `DATABASE_URL` is empty |
| `API_KEY` | empty | Legacy credential for the default tenant; bearer sessions authenticate tenant-scoped business requests |
| `PLATFORM_ADMIN_EMAILS` | empty | Comma-separated existing Inventra login emails allowed to access the developer console; configure only on the API service |
| `CORS_ORIGINS` | empty | Comma-separated exact frontend origins allowed to call the API |
| `APP_ENV` | empty | Set to `production` to require an API key of at least 32 characters at startup |

For local use, keep the database file outside source control. For a container, mount a persistent volume at `/data`.

### Developer console access

The **Platform admin** area is available only to accounts whose exact login email is listed in the API service's `PLATFORM_ADMIN_EMAILS` environment variable. Set one or more existing account emails as a comma-separated list in Render (for example, `developer@example.com`). Sign in to Inventra with that account; the Platform admin navigation item appears after the API confirms the allowlist. This setting is server-side and must never be replaced with a client-side role or browser flag. The developer console reports safe readiness indicators only; secret values remain in Render and provider dashboards.

## Run with Docker Compose

```bash
cp .env.example .env
# Edit .env and replace API_KEY with a unique random value (32+ characters).
docker compose up --build -d
docker compose ps
docker compose logs -f inventra
```

The Compose configuration stores the SQLite database in a named Docker volume, enables production-mode API-key validation and includes a health check. The API is available at `http://localhost:8080` unless `TOUCHIN_PORT` is changed in `.env` (the variable name is retained for compatibility).

Stop the service without deleting its database:

```bash
docker compose down
```

To remove the database as well, explicitly run `docker compose down -v`. This permanently deletes the named data volume.

## Run with Docker directly

```bash
docker build -t inventra .
docker run --rm -p 8080:8080 -v inventra-data:/data \
  -e APP_ENV=production \
  -e API_KEY="replace-with-a-unique-random-secret-of-32-characters-or-more" \
  inventra
```

The service refuses to start in production mode with a missing or weak key. The `/health` endpoint checks database connectivity and returns HTTP 503 when the database is unavailable.

Check service health:

```bash
curl http://localhost:8080/health
```

For legacy default-tenant requests, send the key as `X-API-Key`. For business accounts, send `Authorization: Bearer <token>`. Do not commit `.env` or share credentials in screenshots, logs or source control.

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

When `DATABASE_URL` is set, Inventra connects to PostgreSQL and expects the committed SQL migrations in `migrations/` to have been applied first. Without it, Inventra uses SQLite and runs the additive local schema migration automatically. Existing SQLite data is not automatically copied to PostgreSQL; migrate it with a reviewed export/import before switching a live installation. Cross-tenant reads and writes are constrained by tenant IDs, including transaction paths and reporting joins.

**Catalog uniqueness:** PostgreSQL enforces branch-code and product-SKU uniqueness per tenant. Existing SQLite installations are upgraded with a data-preserving table rebuild; IDs and catalog records are retained.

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

### Optional password recovery email configuration

The forgot-password flow sends a single-use link that expires after 30 minutes. Configure these values on the **staging API service** before testing email delivery; keep credentials in Render environment settings, never in Git or the frontend.

| Variable | Purpose |
|---|---|
| `RESEND_API_KEY` | Resend API key with permission to send email |
| `RESEND_FROM` | Sender address on a domain verified in Resend, e.g. `Inventra <no-reply@example.com>` |
| `RESET_PASSWORD_URL` | Public dashboard origin, e.g. `https://inventra-staging-dashboard.onrender.com/` |

Email is sent through the Resend HTTPS API (port 443), avoiding SMTP port restrictions on hosting platforms. The reset token is carried in the URL fragment, stored server-side only as a SHA-256 hash, and can be consumed once. Successful resets revoke all active sessions. Reset request responses do not disclose whether an email belongs to an account.
