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
gpg --output - touchin-postgres.dump.gz.gpg | gunzip | psql "$RECOVERY_DATABASE_URL"
```

When prompted, enter the backup passphrase. Verify that the restored database contains the expected tenant, product, stock and sales records before considering the backup usable. Never test a restore against the live production database.

**Important:** this workflow stores 30 days of encrypted backup artifacts in GitHub Actions. It is not a point-in-time recovery system. For stronger production resilience, enable provider-managed PostgreSQL point-in-time recovery as well and periodically test a restore. GitHub Actions scheduled runs can be delayed by GitHub; use the manual workflow run to validate setup immediately.

## Application health and monitoring

Render uses `GET /health` as the service health-check path. The endpoint checks database connectivity and reports database latency, application uptime and check time. A database connection failure returns HTTP 503.

Use the Render service's Metrics tab to review CPU, memory, request volume and latency. Configure Render failure notifications for service deploy failures and crashes. The in-app **Stock alerts** page displays branch-level products at or below their reorder levels.

## Account security

The **Sessions** page lists the current account's active sessions for the selected business. Users can revoke other sessions; raw session tokens are never returned by the API. Session revocations are recorded in the tenant-scoped Activity log.
