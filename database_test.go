package main

import "testing"

func TestRebindQuery(t *testing.T) {
	got := rebindQuery(`SELECT * FROM products WHERE id = ? AND sku = ? AND note = '?' AND label = "?"`, "postgres")
	want := `SELECT * FROM products WHERE id = $1 AND sku = $2 AND note = '?' AND label = "?"`
	if got != want { t.Fatalf("rebindQuery() = %q, want %q", got, want) }
	if got := rebindQuery("SELECT * FROM products WHERE id = ?", "sqlite"); got != "SELECT * FROM products WHERE id = ?" {
		t.Fatalf("SQLite query changed unexpectedly: %q", got)
	}
}
