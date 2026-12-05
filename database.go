package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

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

func openRuntimeDB(path string) (*database, error) {
	if dsn := strings.TrimSpace(getenv("DATABASE_URL", "")); dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil { return nil, err }
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * 60 * 1e9)
		ctx, cancel := context.WithTimeout(context.Background(), 10*1e9)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			db.Close()
			return nil, fmt.Errorf("connect PostgreSQL: %w", err)
		}
		return &database{DB: db, dialect: "postgres"}, nil
	}
	db, err := openDB(path)
	if err != nil { return nil, err }
	return &database{DB: db, dialect: "sqlite"}, nil
}
