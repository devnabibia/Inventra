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
		`CREATE TABLE IF NOT EXISTS password_reset_tokens (
			token_hash TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_password_reset_user ON password_reset_tokens(user_id, expires_at)`,
		`CREATE TABLE IF NOT EXISTS password_reset_requests (
			request_key TEXT PRIMARY KEY,
			email_hash TEXT NOT NULL,
			ip_hash TEXT NOT NULL,
			requested_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_password_reset_requests_email ON password_reset_requests(email_hash, requested_at)`,
		`CREATE INDEX IF NOT EXISTS idx_password_reset_requests_ip ON password_reset_requests(ip_hash, requested_at)`,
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
		`CREATE TABLE IF NOT EXISTS tenant_tax_settings (
			tenant_id INTEGER PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
			tax_rate_bps INTEGER NOT NULL DEFAULT 0 CHECK (tax_rate_bps >= 0 AND tax_rate_bps <= 100000),
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS payment_intents (
			id TEXT PRIMARY KEY,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			provider TEXT NOT NULL CHECK(provider IN ('mpesa','card')),
			amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
			status TEXT NOT NULL CHECK(status IN ('pending','paid','failed')),
			phone TEXT, provider_request_id TEXT, provider_reference TEXT, checkout_url TEXT,
			sale_id INTEGER REFERENCES sales(id) ON DELETE SET NULL,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_provider_request
			ON payment_intents(provider,provider_request_id) WHERE provider_request_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_payment_intents_tenant_created
			ON payment_intents(tenant_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS sale_idempotency (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			idempotency_key TEXT NOT NULL,
			sale_id INTEGER NOT NULL REFERENCES sales(id) ON DELETE CASCADE,
			request_hash TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			UNIQUE(tenant_id,idempotency_key)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sale_idempotency_sale ON sale_idempotency(tenant_id,sale_id)`,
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
		`CREATE TABLE IF NOT EXISTS suppliers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			name TEXT NOT NULL, contact_name TEXT, email TEXT, phone TEXT, address TEXT,
			tax_number TEXT, notes TEXT, is_active INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_suppliers_tenant_name ON suppliers(tenant_id,name)`,
		`CREATE TABLE IF NOT EXISTS purchase_orders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			supplier_id INTEGER NOT NULL REFERENCES suppliers(id) ON DELETE RESTRICT,
			branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE RESTRICT,
			order_number TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'draft'
			CHECK(status IN ('draft','ordered','partially_received','received','cancelled')),
			notes TEXT, subtotal_cents INTEGER NOT NULL DEFAULT 0 CHECK(subtotal_cents >= 0),
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(tenant_id,order_number)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_purchase_orders_tenant_date ON purchase_orders(tenant_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS purchase_order_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			purchase_order_id INTEGER NOT NULL REFERENCES purchase_orders(id) ON DELETE CASCADE,
			product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE RESTRICT,
			quantity_ordered INTEGER NOT NULL CHECK(quantity_ordered > 0),
			quantity_received INTEGER NOT NULL DEFAULT 0 CHECK(quantity_received >= 0 AND quantity_received <= quantity_ordered),
			unit_cost_cents INTEGER NOT NULL CHECK(unit_cost_cents >= 0)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_po_items_order ON purchase_order_items(tenant_id,purchase_order_id)`,
		`CREATE TABLE IF NOT EXISTS stock_transfers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			transfer_number TEXT NOT NULL,
			from_branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE RESTRICT,
			to_branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE RESTRICT,
			product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE RESTRICT,
			quantity_requested INTEGER NOT NULL CHECK(quantity_requested > 0),
			quantity_dispatched INTEGER NOT NULL DEFAULT 0 CHECK(quantity_dispatched >= 0),
			quantity_received INTEGER NOT NULL DEFAULT 0 CHECK(quantity_received >= 0 AND quantity_received <= quantity_dispatched),
			status TEXT NOT NULL DEFAULT 'requested' CHECK(status IN ('requested','approved','in_transit','partially_received','received','rejected','cancelled')),
			notes TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
			approved_at TEXT, dispatched_at TEXT, completed_at TEXT,
			UNIQUE(tenant_id,transfer_number), CHECK(from_branch_id <> to_branch_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_stock_transfers_tenant_date ON stock_transfers(tenant_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS stocktakes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE RESTRICT,
			count_number TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'draft' CHECK(status IN ('draft','applied','cancelled')),
			notes TEXT, created_at TEXT NOT NULL, applied_at TEXT,
			UNIQUE(tenant_id,count_number)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_stocktakes_tenant_date ON stocktakes(tenant_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS stocktake_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			stocktake_id INTEGER NOT NULL REFERENCES stocktakes(id) ON DELETE CASCADE,
			product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE RESTRICT,
			expected_quantity INTEGER NOT NULL CHECK(expected_quantity >= 0),
			counted_quantity INTEGER NOT NULL CHECK(counted_quantity >= 0),
			UNIQUE(tenant_id,stocktake_id,product_id)
		)`,
		`CREATE TABLE IF NOT EXISTS customers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			name TEXT NOT NULL, phone TEXT, email TEXT, address TEXT, tax_number TEXT, notes TEXT,
			is_active INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_customers_tenant_name ON customers(tenant_id,name)`,
		`CREATE TABLE IF NOT EXISTS expenses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			branch_id INTEGER REFERENCES branches(id) ON DELETE RESTRICT,
			category TEXT NOT NULL, description TEXT NOT NULL,
			amount_cents INTEGER NOT NULL CHECK(amount_cents > 0),
			spent_at TEXT NOT NULL, created_at TEXT NOT NULL, voided_at TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_expenses_tenant_date ON expenses(tenant_id,spent_at)`,
		`CREATE TABLE IF NOT EXISTS sale_returns (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			sale_id INTEGER NOT NULL REFERENCES sales(id) ON DELETE RESTRICT,
			branch_id INTEGER NOT NULL REFERENCES branches(id) ON DELETE RESTRICT,
			return_number TEXT NOT NULL, reason TEXT NOT NULL,
			refund_method TEXT NOT NULL CHECK(refund_method IN ('cash','mpesa','card')),
			refund_cents INTEGER NOT NULL CHECK(refund_cents >= 0),
			restock INTEGER NOT NULL DEFAULT 1 CHECK(restock IN (0,1)),
			created_at TEXT NOT NULL, UNIQUE(tenant_id,return_number)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sale_returns_tenant_sale ON sale_returns(tenant_id,sale_id)`,
		`CREATE TABLE IF NOT EXISTS sale_return_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
			return_id INTEGER NOT NULL REFERENCES sale_returns(id) ON DELETE CASCADE,
			sale_item_id INTEGER NOT NULL REFERENCES sale_items(id) ON DELETE RESTRICT,
			product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE RESTRICT,
			quantity INTEGER NOT NULL CHECK(quantity > 0),
			unit_price_cents INTEGER NOT NULL CHECK(unit_price_cents >= 0),
			unit_cost_cents INTEGER NOT NULL CHECK(unit_cost_cents >= 0)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sale_return_items_return ON sale_return_items(tenant_id,return_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sale_return_items_sale_item ON sale_return_items(tenant_id,sale_item_id)`,
		`CREATE INDEX IF NOT EXISTS idx_stocktake_items_stocktake ON stocktake_items(tenant_id,stocktake_id)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("create tenant foundation: %w", err)
		}
	}

	// Add POS sale adjustment columns to existing SQLite databases without
	// rebuilding or changing historical sale records.
	saleColumns, err := db.Query("PRAGMA table_info(sales)")
	if err != nil { return fmt.Errorf("inspect sales adjustment columns: %w", err) }
	hasSubtotal, hasDiscount, hasTax := false, false, false
	for saleColumns.Next() {
		var cid, notnull, pk int
		var name, dataType string
		var defaultValue any
		if err := saleColumns.Scan(&cid, &name, &dataType, &notnull, &defaultValue, &pk); err != nil {
			saleColumns.Close()
			return fmt.Errorf("read sales adjustment columns: %w", err)
		}
		switch name {
		case "subtotal_cents": hasSubtotal = true
		case "discount_cents": hasDiscount = true
		case "tax_cents": hasTax = true
		}
	}
	if err := saleColumns.Err(); err != nil { saleColumns.Close(); return err }
	saleColumns.Close()
	if !hasSubtotal { if _, err := db.Exec("ALTER TABLE sales ADD COLUMN subtotal_cents INTEGER NOT NULL DEFAULT 0 CHECK(subtotal_cents >= 0)"); err != nil { return fmt.Errorf("add sales subtotal: %w", err) } }
	if !hasDiscount { if _, err := db.Exec("ALTER TABLE sales ADD COLUMN discount_cents INTEGER NOT NULL DEFAULT 0 CHECK(discount_cents >= 0)"); err != nil { return fmt.Errorf("add sales discount: %w", err) } }
	if !hasTax { if _, err := db.Exec("ALTER TABLE sales ADD COLUMN tax_cents INTEGER NOT NULL DEFAULT 0 CHECK(tax_cents >= 0)"); err != nil { return fmt.Errorf("add sales tax: %w", err) } }
	if _, err := db.Exec("UPDATE sales SET subtotal_cents = total_cents WHERE subtotal_cents = 0 AND discount_cents = 0 AND tax_cents = 0 AND total_cents > 0"); err != nil { return fmt.Errorf("backfill historical sale subtotals: %w", err) }

	// Add the request fingerprint to existing POS idempotency records. An
	// empty fingerprint is retained for legacy keys created before this upgrade.
	idempotencyColumns, err := db.Query("PRAGMA table_info(sale_idempotency)")
	if err != nil { return fmt.Errorf("inspect sale_idempotency columns: %w", err) }
	hasRequestHash := false
	for idempotencyColumns.Next() {
		var cid, notnull, pk int
		var name, dataType string
		var defaultValue any
		if err := idempotencyColumns.Scan(&cid, &name, &dataType, &notnull, &defaultValue, &pk); err != nil {
			idempotencyColumns.Close()
			return fmt.Errorf("read sale_idempotency columns: %w", err)
		}
		if name == "request_hash" { hasRequestHash = true }
	}
	if err := idempotencyColumns.Err(); err != nil { idempotencyColumns.Close(); return err }
	idempotencyColumns.Close()
	if !hasRequestHash {
		if _, err := db.Exec("ALTER TABLE sale_idempotency ADD COLUMN request_hash TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("add sale_idempotency request_hash: %w", err)
		}
	}

	// Add the customer link to legacy sales tables without rebuilding existing data.
	salesColumns, err := db.Query("PRAGMA table_info(sales)")
	if err != nil { return fmt.Errorf("inspect sales columns: %w", err) }
	hasCustomerID := false
	for salesColumns.Next() {
		var cid, notnull, pk int
		var name, dataType string
		var defaultValue any
		if err := salesColumns.Scan(&cid, &name, &dataType, &notnull, &defaultValue, &pk); err != nil {
			salesColumns.Close()
			return fmt.Errorf("read sales columns: %w", err)
		}
		if name == "customer_id" { hasCustomerID = true }
	}
	if err := salesColumns.Err(); err != nil { salesColumns.Close(); return err }
	salesColumns.Close()
	if !hasCustomerID {
		if _, err := db.Exec("ALTER TABLE sales ADD COLUMN customer_id INTEGER"); err != nil {
			return fmt.Errorf("add sales customer_id: %w", err)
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

	if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_sales_customer ON sales(tenant_id,customer_id)"); err != nil {
		return fmt.Errorf("index sales customer: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tenant migration: %w", err)
	}
	return nil
}
