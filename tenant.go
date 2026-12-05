package main

import (
	"database/sql"
	"fmt"
)

// ensureTenantFoundation is an additive, idempotent migration. Existing rows
// are assigned to the legacy default business so an upgrade preserves data.
// Inventory handlers scope reads and writes by the authenticated tenant ID.
// Branch codes and product SKUs retain legacy global UNIQUE constraints; a
// separate table-rebuild migration is required before they can be unique per
// tenant without risking existing database contents.
func ensureTenantFoundation(db *sql.DB) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS tenants (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			slug TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT NOT NULL COLLATE NOCASE UNIQUE,
			password_hash TEXT NOT NULL,
			full_name TEXT NOT NULL,
			is_active INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS memberships (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			role TEXT NOT NULL CHECK (role IN ('owner','manager','staff')),
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (tenant_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			token_hash TEXT NOT NULL UNIQUE,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_memberships_user ON memberships(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expiry ON sessions(expires_at)`,
		`CREATE TABLE IF NOT EXISTS audit_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
			action TEXT NOT NULL,
			method TEXT NOT NULL,
			path TEXT NOT NULL,
			status INTEGER NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_tenant_created ON audit_events(tenant_id, id)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("create tenant foundation: %w", err)
		}
	}

	// Upgrade databases created before sessions were bound to a tenant.
	rows, err := db.Query("PRAGMA table_info(sessions)")
	if err != nil { return fmt.Errorf("inspect sessions columns: %w", err) }
	hasSessionTenant := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return fmt.Errorf("read sessions columns: %w", err)
		}
		if name == "tenant_id" { hasSessionTenant = true }
	}
	if err := rows.Err(); err != nil { rows.Close(); return err }
	rows.Close()
	if !hasSessionTenant {
		if _, err := db.Exec("ALTER TABLE sessions ADD COLUMN tenant_id INTEGER NOT NULL DEFAULT 1"); err != nil {
			return fmt.Errorf("add session tenant_id: %w", err)
		}
		if _, err := db.Exec(`UPDATE sessions SET tenant_id=COALESCE((SELECT tenant_id FROM memberships WHERE memberships.user_id=sessions.user_id ORDER BY memberships.id LIMIT 1),1)`); err != nil {
			return fmt.Errorf("backfill session tenant_id: %w", err)
		}
	}
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_sessions_tenant_user ON sessions(tenant_id,user_id)"); err != nil {
		return fmt.Errorf("index sessions tenant: %w", err)
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin tenant migration: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`INSERT OR IGNORE INTO tenants(id, name, slug)
		VALUES (1, 'Default Business', 'default')`); err != nil {
		return fmt.Errorf("seed default tenant: %w", err)
	}

	// Additive columns keep existing table data and IDs intact. The default
	// tenant ID ensures legacy write paths continue to belong to the default
	// business while tenant-aware handlers are introduced in later steps.
	tables := []string{"branches", "products", "stock", "stock_movements", "sales", "sale_items"}
	for _, table := range tables {
		rows, err := tx.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			return fmt.Errorf("inspect %s columns: %w", table, err)
		}
		hasTenantID := false
		for rows.Next() {
			var cid, notnull, pk int
			var name, dataType string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &dataType, &notnull, &defaultValue, &pk); err != nil {
				rows.Close()
				return fmt.Errorf("read %s columns: %w", table, err)
			}
			if name == "tenant_id" {
				hasTenantID = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("finish inspecting %s: %w", table, err)
		}
		rows.Close()

		if !hasTenantID {
			query := "ALTER TABLE " + table + " ADD COLUMN tenant_id INTEGER NOT NULL DEFAULT 1"
			if _, err := tx.Exec(query); err != nil {
				return fmt.Errorf("add tenant_id to %s: %w", table, err)
			}
		}
		indexName := "idx_" + table + "_tenant_id"
		if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS " + indexName + " ON " + table + "(tenant_id)"); err != nil {
			return fmt.Errorf("index %s: %w", table, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tenant migration: %w", err)
	}
	return nil
}
