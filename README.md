# TouchIn

TouchIn is a Go-based, multi-branch inventory and sales API for small and growing businesses. It provides a reliable stock ledger, transactional sales, branch transfers and business reports.

## Current capabilities

- Branch and product management
- Product search, categories, pagination and soft deletion
- Stock receiving, adjustments and inter-branch transfers
- Stock movement ledger for traceability
- Sales creation, history and voiding
- Oversell protection with transactional stock deductions
- Sales summaries, top products, branch performance, low-stock alerts and inventory valuation
- Optional shared API-key protection
- Database-aware health endpoint and graceful HTTP shutdown

## Technology

- Svelte 5 + Vite dashboard in [`web/`](web/README.md)

- Go (version declared in [go.mod](go.mod))
- `net/http` with method-aware routing
- SQLite using the pure-Go `modernc.org/sqlite` driver
- Docker multi-stage build

Money is stored as integer cents. Sales retain the unit price and cost at the time of sale, so historical reports are not changed by later product edits.

## Run locally

Start the API in one terminal and the dashboard in another:

```bash
go run .
cd web
npm install
npm run dev
```

Open `http://localhost:5173`. The Vite proxy forwards `/api` requests to the Go API on port 8080.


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
| `DB_PATH` | `inventory.db` | SQLite database path |
| `API_KEY` | empty | Legacy credential for the default tenant; bearer sessions authenticate tenant-scoped business requests |
| `CORS_ORIGINS` | empty | Comma-separated exact frontend origins allowed to call the API; keep empty for same-origin/local proxy use |
| `APP_ENV` | empty | Set to `production` to require an API key of at least 32 characters at startup |

For local use, keep the database file outside source control. For a container, mount a persistent volume at `/data`.

## Run with Docker Compose

```bash
cp .env.example .env
# Edit .env and replace API_KEY with a unique random value (32+ characters).
docker compose up --build -d
docker compose ps
docker compose logs -f touchin
```

The Compose configuration stores the SQLite database in a named Docker volume, enables production-mode API-key validation and includes a health check. The API is available at `http://localhost:8080` unless `TOUCHIN_PORT` is changed in `.env`.

To stop the service without deleting its database:

```bash
docker compose down
```

To remove the database as well, explicitly run `docker compose down -v`. This permanently deletes the named data volume.

## Run with Docker directly

```bash
docker build -t touchin .
docker run --rm -p 8080:8080 -v touchin-data:/data \
  -e APP_ENV=production \
  -e API_KEY="replace-with-a-unique-random-secret-of-32-characters-or-more" \
  touchin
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
| Authentication | `POST /auth/register`, `POST /auth/login`, `GET /auth/me`, `POST /auth/logout` |
| Branches | `POST/GET /branches`, `GET/PATCH /branches/{id}` |
| Products | `POST/GET /products`, `GET/PATCH/DELETE /products/{id}` |
| Stock | `GET /stock`, `POST /stock/receive`, `/stock/adjust`, `/stock/transfer`, `GET /stock/movements` |
| Sales | `POST/GET /sales`, `GET /sales/{id}`, `POST /sales/{id}/void` |
| Reports | `/reports/sales-summary`, `/reports/top-products`, `/reports/branch-performance`, `/reports/low-stock`, `/reports/inventory-valuation` |

List endpoints support `limit` and `offset`. Date filters accept RFC 3339 timestamps or `YYYY-MM-DD`; a date-only `date_to` includes the full day. JSON errors use the shape `{"error":"..."}`.

## Example workflow

```bash
curl -X POST http://localhost:8080/branches \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $API_KEY" \
  -d '{"code":"NBO","name":"Nairobi"}'

curl -X POST http://localhost:8080/products \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $API_KEY" \
  -d '{"sku":"A1","name":"Widget","unit_price":10.10,"cost_price":6.05,"reorder_level":5}'

curl -X POST http://localhost:8080/stock/receive \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $API_KEY" \
  -d '{"branch_id":1,"product_id":1,"quantity":20}'

curl -X POST http://localhost:8080/sales \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $API_KEY" \
  -d '{"branch_id":1,"items":[{"product_id":1,"quantity":3}]}'
```

## Authentication endpoints

Registration creates a business tenant, an owner membership and a bearer session in one database transaction. Passwords are stored as salted PBKDF2-HMAC-SHA256 hashes; session tokens are random values and only their SHA-256 hashes are stored in SQLite. Sessions expire after 30 days.

Register:

```bash
curl -X POST http://localhost:8080/auth/register \
  -H 'Content-Type: application/json' \
  -d '{"business_name":"Nabibia Stores","full_name":"Your Name","email":"you@example.com","password":"use-a-long-unique-password"}'
```

Login uses `POST /auth/login` with `email` and `password`. The response returns a bearer token. Send it as `Authorization: Bearer <token>` to `GET /auth/me`; revoke it with `POST /auth/logout`. Keep bearer tokens private and use HTTPS outside local development.

Inventory endpoints accept the bearer token returned by registration or login. The authenticated membership determines the tenant used for branch, product, stock, sale and report queries. The legacy API key remains available for the original default tenant during migration; treat it as a powerful default-tenant credential and do not distribute it to normal business users.

## Tenant isolation and roles

On startup, TouchIn creates tenant, user, membership and session tables, adds `tenant_id` columns to the existing inventory tables, and assigns pre-existing rows to the `default` tenant. The migration is additive and repeatable.

Bearer-authenticated inventory requests are scoped to the user's business. Cross-tenant reads and writes are constrained by tenant IDs, including transaction paths and reporting joins. Owner and manager memberships can manage branches and products. Staff memberships can perform stock operations and sales actions; read access is available to all authenticated roles. Login attempts are rate-limited per client IP.

The original global uniqueness constraints on branch codes and product SKUs are retained for compatibility. This means two different businesses cannot yet reuse the same branch code or SKU, even though their records are isolated.

For production, configure a strong `API_KEY` as required by the current runtime configuration. That key grants access to the default tenant and should be treated like an administrator credential. Business users should use their own bearer sessions. Use HTTPS, keep session tokens private, and never expose an instance with an empty API key outside local development.

## Quality checks

GitHub Actions runs race-enabled tests and a compile check on pushes and pull requests. HTTP responses include baseline security headers.
