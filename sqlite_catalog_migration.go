package main

import (
	"database/sql"
	"fmt"
)

// migrateTenantScopedCatalogKeys rebuilds the legacy SQLite catalog tables so
// branch codes and product SKUs are unique within a business, not globally.
func migrateTenantScopedCatalogKeys(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		return fmt.Errorf("create SQLite migration ledger: %w", err)
	}
	var applied int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = '014_tenant_scoped_catalog_keys'`).Scan(&applied); err != nil {
		return err
	}
	if applied == 0 {
		if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
			return fmt.Errorf("disable SQLite foreign keys for catalog rebuild: %w", err)
		}
		tx, err := db.Begin()
		if err != nil { return err }
		defer tx.Rollback()

		if _, err := tx.Exec(`CREATE TABLE branches_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT, code TEXT NOT NULL, name TEXT NOT NULL,
			address TEXT, is_active INTEGER NOT NULL DEFAULT 1, tenant_id INTEGER NOT NULL DEFAULT 1
		)`); err != nil { return fmt.Errorf("create tenant branches table: %w", err) }
		if _, err := tx.Exec(`INSERT INTO branches_new(id,code,name,address,is_active,tenant_id)
			SELECT id,code,name,address,is_active,tenant_id FROM branches`); err != nil {
			return fmt.Errorf("copy branches: %w", err)
		}
		if _, err := tx.Exec("DROP TABLE branches"); err != nil { return fmt.Errorf("replace branches: %w", err) }
		if _, err := tx.Exec("ALTER TABLE branches_new RENAME TO branches"); err != nil { return fmt.Errorf("rename branches: %w", err) }
		if _, err := tx.Exec("CREATE UNIQUE INDEX idx_branches_tenant_code ON branches(tenant_id,code)"); err != nil {
			return fmt.Errorf("index tenant branch codes: %w", err)
		}
		if _, err := tx.Exec("CREATE INDEX idx_branches_tenant_id ON branches(tenant_id)"); err != nil {
			return fmt.Errorf("index branches tenant: %w", err)
		}
		if _, err := tx.Exec(`CREATE TABLE products_new (
			id INTEGER PRIMARY KEY AUTOINCREMENT, sku TEXT NOT NULL, name TEXT NOT NULL, category TEXT,
			unit_price_cents INTEGER NOT NULL CHECK(unit_price_cents >= 0),
			cost_price_cents INTEGER NOT NULL DEFAULT 0 CHECK(cost_price_cents >= 0),
			reorder_level INTEGER NOT NULL DEFAULT 10 CHECK(reorder_level >= 0),
			is_active INTEGER NOT NULL DEFAULT 1, tenant_id INTEGER NOT NULL DEFAULT 1
		)`); err != nil { return fmt.Errorf("create tenant products table: %w", err) }
		if _, err := tx.Exec(`INSERT INTO products_new(id,sku,name,category,unit_price_cents,cost_price_cents,reorder_level,is_active,tenant_id)
			SELECT id,sku,name,category,unit_price_cents,cost_price_cents,reorder_level,is_active,tenant_id FROM products`); err != nil {
			return fmt.Errorf("copy products: %w", err)
		}
		if _, err := tx.Exec("DROP TABLE products"); err != nil { return fmt.Errorf("replace products: %w", err) }
		if _, err := tx.Exec("ALTER TABLE products_new RENAME TO products"); err != nil { return fmt.Errorf("rename products: %w", err) }
		if _, err := tx.Exec("CREATE UNIQUE INDEX idx_products_tenant_sku ON products(tenant_id,sku)"); err != nil {
			return fmt.Errorf("index tenant product SKUs: %w", err)
		}
		if _, err := tx.Exec("CREATE INDEX idx_products_category ON products(tenant_id,category)"); err != nil {
			return fmt.Errorf("index product categories: %w", err)
		}
		if _, err := tx.Exec("INSERT INTO schema_migrations(version) VALUES ('014_tenant_scoped_catalog_keys')"); err != nil {
			return fmt.Errorf("record catalog migration: %w", err)
		}
		if err := tx.Commit(); err != nil { return fmt.Errorf("commit catalog migration: %w", err) }
		if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil { return fmt.Errorf("re-enable SQLite foreign keys: %w", err) }
	}

	// A SKU identifies a product variant together with its name. Keep SKU
	// duplicates when names differ, but reject the same SKU/name pair within
	// one tenant (case-insensitive for names).
	var nameMigrationApplied int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = '015_sku_name_product_key'`).Scan(&nameMigrationApplied); err != nil {
		return err
	}
	if nameMigrationApplied == 0 {
		tx, err := db.Begin()
		if err != nil { return err }
		defer tx.Rollback()
		if _, err := tx.Exec("DROP INDEX IF EXISTS idx_products_tenant_sku"); err != nil {
			return fmt.Errorf("remove SKU-only product index: %w", err)
		}
		if _, err := tx.Exec("CREATE UNIQUE INDEX idx_products_tenant_sku_name ON products(tenant_id,sku,lower(name))"); err != nil {
			return fmt.Errorf("index tenant SKU/name product keys: %w", err)
		}
		if _, err := tx.Exec("INSERT INTO schema_migrations(version) VALUES ('015_sku_name_product_key')"); err != nil {
			return fmt.Errorf("record SKU/name migration: %w", err)
		}
		if err := tx.Commit(); err != nil { return fmt.Errorf("commit SKU/name migration: %w", err) }
	}
	var violations int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil {
		return fmt.Errorf("verify SQLite foreign keys: %w", err)
	}
	if violations != 0 { return fmt.Errorf("SQLite catalog migration left %d foreign-key violations", violations) }
	return nil
}


// ensureProductBarcodeColumn upgrades existing SQLite catalogues without rebuilding product rows.
func ensureProductBarcodeColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(products)`)
	if err != nil { return fmt.Errorf("inspect product columns: %w", err) }
	found := false
	for rows.Next() {
		var cid, notnull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notnull, &defaultValue, &primaryKey); err != nil { rows.Close(); return fmt.Errorf("read product columns: %w", err) }
		if name == "barcode" { found = true }
	}
	if err := rows.Err(); err != nil { rows.Close(); return err }
	rows.Close()
	if !found {
		if _, err := db.Exec(`ALTER TABLE products ADD COLUMN barcode TEXT`); err != nil { return fmt.Errorf("add product barcode column: %w", err) }
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_products_tenant_barcode ON products(tenant_id, lower(barcode)) WHERE barcode IS NOT NULL AND trim(barcode) <> ''`); err != nil {
		return fmt.Errorf("index tenant product barcodes: %w", err)
	}
	return nil
}
