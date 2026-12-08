package main

import (
	"database/sql"
	"fmt"
)

// ensureSQLiteStockBatchLineage installs the SQLite equivalent of migration 021.
func ensureSQLiteStockBatchLineage(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return fmt.Errorf("create SQLite migration ledger: %w", err)
	}
	const version = "021_stock_batch_lineage"
	var applied int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version).Scan(&applied); err != nil {
		return fmt.Errorf("check stock batch lineage migration: %w", err)
	}
	if applied != 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin stock batch lineage migration: %w", err)
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE IF NOT EXISTS sale_batch_allocations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL,
			sale_item_id INTEGER NOT NULL,
			batch_id INTEGER NOT NULL,
			quantity_allocated INTEGER NOT NULL CHECK(quantity_allocated > 0),
			quantity_restored INTEGER NOT NULL DEFAULT 0 CHECK(quantity_restored >= 0 AND quantity_restored <= quantity_allocated),
			UNIQUE(tenant_id,sale_item_id,batch_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sale_batch_allocations_item ON sale_batch_allocations(tenant_id,sale_item_id)`,
		`CREATE TABLE IF NOT EXISTS transfer_batch_allocations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL,
			transfer_id INTEGER NOT NULL,
			source_batch_id INTEGER NOT NULL,
			destination_batch_id INTEGER,
			quantity_dispatched INTEGER NOT NULL CHECK(quantity_dispatched > 0),
			quantity_received INTEGER NOT NULL DEFAULT 0 CHECK(quantity_received >= 0 AND quantity_received <= quantity_dispatched),
			UNIQUE(tenant_id,transfer_id,source_batch_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_transfer_batch_allocations_transfer ON transfer_batch_allocations(tenant_id,transfer_id)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("apply SQLite stock batch lineage schema: %w", err)
		}
	}
	if _, err := tx.Exec("INSERT INTO schema_migrations(version) VALUES (?)", version); err != nil {
		return fmt.Errorf("record SQLite stock batch lineage migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite stock batch lineage migration: %w", err)
	}
	return nil
}
