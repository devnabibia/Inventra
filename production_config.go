package main

import (
	"errors"
	"strings"
)

// Production must use a durable PostgreSQL database. Render's free filesystem
// is ephemeral, so silently falling back to SQLite would risk data loss.
func validateProductionDatabase(appEnv, databaseURL string) error {
	if strings.EqualFold(strings.TrimSpace(appEnv), "production") && strings.TrimSpace(databaseURL) == "" {
		return errors.New("production requires DATABASE_URL; SQLite is only for local development")
	}
	return nil
}
