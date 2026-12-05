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

- Go (version declared in [go.mod](go.mod))
- `net/http` with method-aware routing
- SQLite using the pure-Go `modernc.org/sqlite` driver
- Docker multi-stage build

Money is stored as integer cents. Sales retain the unit price and cost at the time of sale, so historical reports are not changed by later product edits.

## Run locally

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
| `API_KEY` | empty | When set, require `X-API-Key` on inventory routes; `/health` and `/auth/*` are excluded |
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

For protected routes, send the key as `X-API-Key`. Do not commit `.env` or share the key in screenshots, logs or source control.

## API overview

| Area | Endpoints |
|---|---|
| Health | `GET /health` |\n| Authentication | `POST /auth/register`, `POST /auth/login`, `GET /auth/me`, `POST /auth/logout` |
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

**Important limitation:** these endpoints establish accounts and sessions, but the existing inventory handlers have not yet been converted to session-based authorization or tenant-scoped SQL. Inventory routes continue to use the legacy API key. Account registration must not be treated as enabling isolated multi-tenant inventory access.

## Tenant migration foundation

On startup, TouchIn now creates the tenant, user, membership and session tables, adds a `tenant_id` column to the existing inventory tables, and assigns existing records to a `default` business. This migration is additive and safe to run repeatedly; it preserves existing row IDs and inventory data.

This is a migration foundation only. The current HTTP handlers still use the legacy shared API-key model and do not yet authenticate users or scope every query by tenant. Do not create additional business accounts or expose the API as a multi-tenant SaaS until tenant-aware authorization is implemented and cross-tenant isolation tests pass.

## Important production note

The current API is still a single-tenant API protected by one shared API key. Before onboarding multiple independent businesses, it needs tenant isolation, user authentication, role-based permissions, database migrations and per-tenant data access controls. Do not expose an unconfigured instance publicly with business data.

## Quality checks

GitHub Actions runs race-enabled tests and a compile check on pushes and pull requests. HTTP responses include baseline security headers.
