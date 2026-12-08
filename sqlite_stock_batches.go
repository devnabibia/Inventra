package main

import (
	"database/sql"
	"fmt"
)

// ensureSQLiteStockBatches installs the SQLite equivalent of migration 020.
// It is safe to run on every startup and keeps local/test databases aligned
// with the PostgreSQL schema used by production.
func ensureSQLiteStockBatches(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return fmt.Errorf("create SQLite migration ledger: %w", err)
	}

	const version = "020_stock_batches_expiry"
	var applied int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version).Scan(&applied); err != nil {
		return fmt.Errorf("check stock batch migration: %w", err)
	}
	if applied != 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin stock batch migration: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS stock_batches (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
		branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
		product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
		supplier_id INTEGER REFERENCES suppliers(id) ON DELETE SET NULL,
		batch_number TEXT NOT NULL,
		quantity_received INTEGER NOT NULL CHECK (quantity_received > 0),
		quantity_remaining INTEGER NOT NULL CHECK (
			quantity_remaining >= 0 AND quantity_remaining <= quantity_received
		),
		received_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		expiry_date TEXT,
		notes TEXT,
		created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		UNIQUE (tenant_id, branch_id, product_id, batch_number)
	)`)
	if err != nil {
		return fmt.Errorf("create SQLite stock batches: %w", err)
	}
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS idx_stock_batches_expiry
			ON stock_batches (tenant_id, expiry_date) WHERE expiry_date IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_stock_batches_product_branch
			ON stock_batches (tenant_id, branch_id, product_id, expiry_date)`,
		`CREATE INDEX IF NOT EXISTS idx_stock_batches_supplier
			ON stock_batches (tenant_id, supplier_id) WHERE supplier_id IS NOT NULL`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("create SQLite stock batch index: %w", err)
		}
	}
	if _, err := tx.Exec("INSERT INTO schema_migrations(version) VALUES (?)", version); err != nil {
		return fmt.Errorf("record SQLite stock batch migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite stock batch migration: %w", err)
	}
	return nil
}
