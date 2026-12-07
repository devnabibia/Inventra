package main

import (
	"strings"
	"testing"
	"time"
)

func TestRebindQuery(t *testing.T) {
	got := rebindQuery(`SELECT * FROM products WHERE id = ? AND sku = ? AND note = '?' AND label = "?"`, "postgres")
	want := `SELECT * FROM products WHERE id = $1 AND sku = $2 AND note = '?' AND label = "?"`
	if got != want { t.Fatalf("rebindQuery() = %q, want %q", got, want) }
	if got := rebindQuery("SELECT * FROM products WHERE id = ?", "sqlite"); got != "SELECT * FROM products WHERE id = ?" {
		t.Fatalf("SQLite query changed unexpectedly: %q", got)
	}
}

func TestRuntimeDBPoolConfigDefaults(t *testing.T) {
	cfg, err := runtimeDBPoolConfig(func(string) string { return "" })
	if err != nil { t.Fatal(err) }
	if cfg.maxOpen != 10 || cfg.maxIdle != 5 || cfg.connMaxLifetime != 30*time.Minute || cfg.connMaxIdleTime != 5*time.Minute {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestRuntimeDBPoolConfigOverrides(t *testing.T) {
	values := map[string]string{
		"DB_MAX_OPEN_CONNS": "40",
		"DB_MAX_IDLE_CONNS": "12",
		"DB_CONN_MAX_LIFETIME": "45m",
		"DB_CONN_MAX_IDLE_TIME": "3m",
	}
	cfg, err := runtimeDBPoolConfig(func(key string) string { return values[key] })
	if err != nil { t.Fatal(err) }
	if cfg.maxOpen != 40 || cfg.maxIdle != 12 || cfg.connMaxLifetime != 45*time.Minute || cfg.connMaxIdleTime != 3*time.Minute {
		t.Fatalf("unexpected overrides: %+v", cfg)
	}
}

func TestRuntimeDBPoolConfigRejectsUnsafeValues(t *testing.T) {
	cases := []map[string]string{
		{"DB_MAX_OPEN_CONNS": "0"},
		{"DB_MAX_OPEN_CONNS": "501"},
		{"DB_MAX_OPEN_CONNS": "not-a-number"},
		{"DB_MAX_OPEN_CONNS": "5", "DB_MAX_IDLE_CONNS": "6"},
		{"DB_MAX_IDLE_CONNS": "-1"},
		{"DB_CONN_MAX_LIFETIME": "0s"},
		{"DB_CONN_MAX_IDLE_TIME": "forever"},
	}
	for _, values := range cases {
		_, err := runtimeDBPoolConfig(func(key string) string { return values[key] })
		if err == nil { t.Errorf("expected invalid config to fail for %v", values) }
	}
}

func TestRuntimeDBPoolConfigErrorNamesVariable(t *testing.T) {
	_, err := runtimeDBPoolConfig(func(key string) string {
		if key == "DB_MAX_OPEN_CONNS" { return "invalid" }
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "DB_MAX_OPEN_CONNS") {
		t.Fatalf("expected useful variable-specific error, got %v", err)
	}
}
