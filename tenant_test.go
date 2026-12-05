package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestTenantFoundationBackfillsLegacyRowsAndIsIdempotent(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	legacyTables := []string{
		`CREATE TABLE branches (id INTEGER PRIMARY KEY, code TEXT NOT NULL, name TEXT NOT NULL)`,
		`CREATE TABLE products (id INTEGER PRIMARY KEY, sku TEXT NOT NULL, name TEXT NOT NULL)`,
		`CREATE TABLE stock (id INTEGER PRIMARY KEY, branch_id INTEGER, product_id INTEGER, quantity INTEGER)`,
		`CREATE TABLE stock_movements (id INTEGER PRIMARY KEY, branch_id INTEGER, product_id INTEGER, type TEXT)`,
		`CREATE TABLE sales (id INTEGER PRIMARY KEY, branch_id INTEGER, total_cents INTEGER)`,
		`CREATE TABLE sale_items (id INTEGER PRIMARY KEY, sale_id INTEGER, product_id INTEGER, quantity INTEGER)`,
	}
	for _, statement := range legacyTables {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO branches(id,code,name) VALUES (7,'OLD','Legacy branch')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO products(id,sku,name) VALUES (9,'OLD-SKU','Legacy product')`); err != nil {
		t.Fatal(err)
	}

	if err := ensureTenantFoundation(db); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	if err := ensureTenantFoundation(db); err != nil {
		t.Fatalf("second migration should be safe: %v", err)
	}

	var tenantID int64
	if err := db.QueryRow(`SELECT tenant_id FROM branches WHERE id = 7`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if tenantID != 1 {
		t.Fatalf("legacy branch tenant_id = %d, want 1", tenantID)
	}
	if err := db.QueryRow(`SELECT tenant_id FROM products WHERE id = 9`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if tenantID != 1 {
		t.Fatalf("legacy product tenant_id = %d, want 1", tenantID)
	}

	var tenantCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tenants WHERE id = 1 AND slug = 'default'`).Scan(&tenantCount); err != nil {
		t.Fatal(err)
	}
	if tenantCount != 1 {
		t.Fatalf("default tenant count = %d, want 1", tenantCount)
	}

	// Legacy inserts continue to be assigned to the default tenant.
	if _, err := db.Exec(`INSERT INTO branches(code,name) VALUES ('NEW','New branch')`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT tenant_id FROM branches WHERE code = 'NEW'`).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if tenantID != 1 {
		t.Fatalf("new legacy row tenant_id = %d, want 1", tenantID)
	}
}
