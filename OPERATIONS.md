# Production operations

## Encrypted PostgreSQL backups

The `.github/workflows/database-backup.yml` workflow creates an encrypted PostgreSQL dump every day at 02:30 UTC (05:30 East Africa Time) and stores the encrypted artifact in GitHub Actions for 30 days. It can also be run manually from **Actions → Daily encrypted database backup → Run workflow**.

Before the first run, add these repository Actions secrets under **Settings → Secrets and variables → Actions**:

- `DATABASE_URL`: the production PostgreSQL connection URL. Use the direct database connection URL, not a frontend-exposed value.
- `BACKUP_ENCRYPTION_KEY`: a long, randomly generated backup-only passphrase. Keep a separate copy in an approved password manager; losing it makes the backups unrecoverable.

The workflow fails clearly if either secret is missing. Backups are encrypted with AES-256 before upload. Only the encrypted artifact is retained by GitHub Actions; the temporary plaintext dump and passphrase file are removed from the runner.

### Restore test

Download an encrypted artifact from the workflow run, then decrypt and restore it to a separate, empty recovery database first:

```bash
# Supply the backup-only passphrase from your password manager.
echo "$BACKUP_ENCRYPTION_KEY" > backup-passphrase
chmod 600 backup-passphrase
gpg --batch --quiet --decrypt --passphrase-file backup-passphrase touchin-postgres.dump.gz.gpg | gunzip -c | psql --set ON_ERROR_STOP=1 "$RECOVERY_DATABASE_URL"
rm -f backup-passphrase
```

Use a separate, empty recovery database and confirm the restore completed without SQL errors. Verify the expected tenant, product, stock and sales records before considering the backup usable. Never test a restore against the live production database. Keep the passphrase out of shell history and logs.

**Important:** this workflow stores 30 days of encrypted backup artifacts in GitHub Actions. It is not a point-in-time recovery system. For stronger production resilience, enable provider-managed PostgreSQL point-in-time recovery as well and periodically test a restore. GitHub Actions scheduled runs can be delayed by GitHub; use the manual workflow run to validate setup immediately.

## Application health and monitoring

Render uses `GET /health` as the service health-check path. The endpoint checks database connectivity and reports database latency, application uptime, check time, and a snapshot of the database connection pool: open, in-use, idle and maximum open connections. A database connection failure returns HTTP 503.

Use the Render service's Metrics tab to review CPU, memory, request volume and latency. Configure Render failure notifications for service deploy failures and crashes. The in-app **Stock alerts** page displays branch-level products at or below their reorder levels.

## Database connection pool sizing

The PostgreSQL pool is configurable per API instance:

| Variable | Default | Allowed value |
| --- | ---: | --- |
| `DB_MAX_OPEN_CONNS` | 10 | 1–500 |
| `DB_CONN_MAX_LIFETIME` | 30m | Positive duration such as `30m`, `90s`, `1h` |
| `DB_CONN_MAX_IDLE_TIME` | 5m | Positive duration such as `30m`, `90s`, `1h` |

These are **per-instance** settings. Before increasing instance count or pool size, calculate:

`maximum application connections = instance count × DB_MAX_OPEN_CONNS`

Reserve additional connections for migrations, administration, monitoring and other services. Keep the aggregate within the actual PostgreSQL connection budget (including any provider pooler limits). Do not raise the pool to an arbitrary large number: too many concurrent database queries can reduce throughput.

Start with conservative values, inspect `/health` pool usage (`in_use` close to `max_open` means requests are queueing) and database active connections, then tune from measured load.

## Staged load test (read-only)

The k6 scenario in `loadtest/inventra-read.js` exercises authenticated product, stock, sales and low-stock reads. It ramps gradually to 1,000 virtual users, holds the target, and checks for under 1% failed requests and p95 latency under 1 second. These are initial acceptance targets, not a claim that production already meets them.

Install k6, then run against a **staging environment with synthetic test data** and a dedicated test account:

```bash
INVENTRA_BASE_URL="https://your-staging-api.example" \
INVENTRA_TOKEN="YOUR_STAGING_USER_BEARER_TOKEN" \
TARGET_VUS=1000 \
k6 run loadtest/inventra-read.js
```

On PowerShell:

```powershell
$env:INVENTRA_BASE_URL="https://your-staging-api.example"
$env:INVENTRA_TOKEN="YOUR_STAGING_USER_BEARER_TOKEN"
$env:TARGET_VUS="1000"
k6 run loadtest/inventra-read.js
```

The script refuses known production hostnames unless `ALLOW_PRODUCTION_LOAD_TEST=true` is explicitly set. Do not set that override without a maintenance window, approval, and a plan to protect customer traffic. The scenario is read-only; it does not create sales, charge M-Pesa/card payments, or mutate stock.

Run at 100, 250, 500 and 1,000 VUs before making a capacity claim. Record p50/p95/p99 latency, request rate, error rate, Render CPU/memory, instance count, database active connections, and pool usage count/duration. Afterward, verify database health and data integrity. A passing read-only test is necessary but not sufficient for checkout capacity: separately validate concurrent stock deduction, idempotent sale retries, tenant isolation and payment callbacks in staging.


