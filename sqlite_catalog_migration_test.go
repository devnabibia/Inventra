package main

import (
	"path/filepath"
	"testing"
)

func TestCatalogKeysAreUniquePerTenant(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "tenant-catalog.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()

	for _, tenant := range []int64{1, 2} {
		if _, err := db.Exec(`INSERT INTO branches(code,name,tenant_id) VALUES(?,?,?)`, "MAIN", "Main", tenant); err != nil {
			t.Fatalf("same branch code should be allowed for tenant %d: %v", tenant, err)
		}
		if _, err := db.Exec(`INSERT INTO products(sku,name,unit_price_cents,tenant_id) VALUES(?,?,?,?)`, "SKU-1", "Product", 100, tenant); err != nil {
			t.Fatalf("same SKU/name should be allowed for tenant %d: %v", tenant, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO branches(code,name,tenant_id) VALUES(?,?,?)`, "MAIN", "Duplicate", 1); err == nil {
		t.Fatal("duplicate branch code within a tenant was accepted")
	}
	if _, err := db.Exec(`INSERT INTO products(sku,name,unit_price_cents,tenant_id) VALUES(?,?,?,?)`, "SKU-1", "Product", 100, 1); err == nil {
		t.Fatal("duplicate SKU/name within a tenant was accepted")
	}
	if _, err := db.Exec(`INSERT INTO products(sku,name,unit_price_cents,tenant_id) VALUES(?,?,?,?)`, "SKU-1", "Different product name", 150, 1); err != nil {
		t.Fatalf("same SKU with a different product name should be allowed: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO products(sku,name,unit_price_cents,tenant_id) VALUES(?,?,?,?)`, "SKU-1", "product", 100, 1); err == nil {
		t.Fatal("SKU/name duplicate differing only by name case was accepted")
	}
	var violations int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if violations != 0 { t.Fatalf("foreign key violations after catalog migration: %d", violations) }
}
