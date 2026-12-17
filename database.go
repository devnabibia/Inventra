package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

// database keeps the API's portable query interface while adapting positional
// placeholders and transaction handling for PostgreSQL.
type database struct {
	*sql.DB
	dialect string
}

type databaseTx struct {
	*sql.Tx
	dialect string
}

func (d *database) Exec(query string, args ...any) (sql.Result, error) {
	return d.DB.Exec(rebindQuery(query, d.dialect), args...)
}
func (d *database) Query(query string, args ...any) (*sql.Rows, error) {
	return d.DB.Query(rebindQuery(query, d.dialect), args...)
}
func (d *database) QueryRow(query string, args ...any) *sql.Row {
	return d.DB.QueryRow(rebindQuery(query, d.dialect), args...)
}
func (t *databaseTx) Exec(query string, args ...any) (sql.Result, error) {
	return t.Tx.Exec(rebindQuery(query, t.dialect), args...)
}
func (t *databaseTx) Query(query string, args ...any) (*sql.Rows, error) {
	return t.Tx.Query(rebindQuery(query, t.dialect), args...)
}
func (t *databaseTx) QueryRow(query string, args ...any) *sql.Row {
	return t.Tx.QueryRow(rebindQuery(query, t.dialect), args...)
}

// rebindQuery converts ? placeholders to PostgreSQL's $1, $2, ... while
// leaving question marks inside quoted SQL strings and identifiers untouched.
func rebindQuery(query, dialect string) string {
	if dialect != "postgres" {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 16)
	var single, double, backtick bool
	arg := 1
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if single {
			out.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(query) && query[i+1] == '\'' {
					i++
					out.WriteByte(query[i])
				} else {
					single = false
				}
			}
			continue
		}
		if double {
			out.WriteByte(ch)
			if ch == '"' {
				if i+1 < len(query) && query[i+1] == '"' {
					i++
					out.WriteByte(query[i])
				} else {
					double = false
				}
			}
			continue
		}
		if backtick {
			out.WriteByte(ch)
			if ch == '`' { backtick = false }
			continue
		}
		switch ch {
		case '\'':
			single = true
			out.WriteByte(ch)
		case '"':
			double = true
			out.WriteByte(ch)
		case '`':
			backtick = true
			out.WriteByte(ch)
		case '?':
			fmt.Fprintf(&out, "$%d", arg)
			arg++
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

func insertID(q dbtx, dialect string, query string, args ...any) (int64, error) {
	if dialect == "postgres" {
		var id int64
		err := q.QueryRow(query+" RETURNING id", args...).Scan(&id)
		return id, err
	}
	res, err := q.Exec(query, args...)
	if err != nil { return 0, err }
	return res.LastInsertId()
}

func databaseDialect(q dbtx) string {
	switch v := q.(type) {
	case *database:
		return v.dialect
	case *databaseTx:
		return v.dialect
	default:
		return "sqlite"
	}
}

type dbPoolConfig struct {
	maxOpen int
	maxIdle int
	connMaxLifetime time.Duration
	connMaxIdleTime time.Duration
}

// runtimeDBPoolConfig is deliberately conservative by default. When running
// multiple API replicas, maxOpen is a per-replica limit and must be budgeted
// against the database provider's total connection allowance.
func runtimeDBPoolConfig(lookup func(string) string) (dbPoolConfig, error) {
	maxOpen, err := positiveEnvInt(lookup, "DB_MAX_OPEN_CONNS", 10, 500)
	if err != nil { return dbPoolConfig{}, err }
	maxIdle, err := nonNegativeEnvInt(lookup, "DB_MAX_IDLE_CONNS", min(5, maxOpen), maxOpen)
	if err != nil { return dbPoolConfig{}, err }
	lifetime, err := positiveEnvDuration(lookup, "DB_CONN_MAX_LIFETIME", 30*time.Minute)
	if err != nil { return dbPoolConfig{}, err }
	idleTime, err := positiveEnvDuration(lookup, "DB_CONN_MAX_IDLE_TIME", 5*time.Minute)
	if err != nil { return dbPoolConfig{}, err }
	return dbPoolConfig{maxOpen: maxOpen, maxIdle: maxIdle, connMaxLifetime: lifetime, connMaxIdleTime: idleTime}, nil
}

func positiveEnvInt(lookup func(string) string, key string, fallback, maxValue int) (int, error) {
	raw := strings.TrimSpace(lookup(key))
	if raw == "" { return fallback, nil }
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > maxValue {
		return 0, fmt.Errorf("%s must be an integer between 1 and %d", key, maxValue)
	}
	return value, nil
}

func nonNegativeEnvInt(lookup func(string) string, key string, fallback, maxValue int) (int, error) {
	raw := strings.TrimSpace(lookup(key))
	if raw == "" { return fallback, nil }
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || value > maxValue {
		return 0, fmt.Errorf("%s must be an integer between 0 and %d", key, maxValue)
	}
	return value, nil
}

func positiveEnvDuration(lookup func(string) string, key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(lookup(key))
	if raw == "" { return fallback, nil }
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive Go duration such as 30m or 5m", key)
	}
	return value, nil
}

func openRuntimeDB(path string) (*database, error) {
	if dsn := strings.TrimSpace(getenv("DATABASE_URL", "")); dsn != "" {
		pool, err := runtimeDBPoolConfig(os.Getenv)
		if err != nil { return nil, err }
		db, err := sql.Open("postgres", dsn)
		if err != nil { return nil, err }
		db.SetMaxOpenConns(pool.maxOpen)
		db.SetMaxIdleConns(pool.maxIdle)
		db.SetConnMaxLifetime(pool.connMaxLifetime)
		db.SetConnMaxIdleTime(pool.connMaxIdleTime)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			return nil, fmt.Errorf("connect PostgreSQL: %w", err)
		}
		// Shift totals and reports filter payments by tenant and cashier shift.
		// Add the index here so existing PostgreSQL databases receive it too.
		if _, err := db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_sale_payments_shift ON sale_payments(tenant_id, cashier_shift_id)"); err != nil {
			db.Close()
			return nil, fmt.Errorf("ensure cashier shift payment index: %w", err)
		}
		return &database{DB: db, dialect: "postgres"}, nil
	}
	db, err := openDB(path)
	if err != nil { return nil, err }
	return &database{DB: db, dialect: "sqlite"}, nil
}
