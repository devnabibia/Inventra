package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestPasswordResetIsSingleUseAndRevokesSessions(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "password-reset.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "Reset Test", "full_name": "Reset User",
		"email": "reset@example.test", "password": "original-password-123",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var created struct { Token string `json:"token"`; User authIdentity `json:"user"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &created); err != nil { t.Fatal(err) }

	rawToken := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if _, err := db.Exec(`INSERT INTO password_reset_tokens(token_hash,user_id,expires_at,created_at) VALUES(?,?,?,?)`,
		tokenHash(rawToken), created.User.UserID, ts(time.Now().UTC().Add(passwordResetLifetime)), ts(time.Now().UTC())); err != nil { t.Fatal(err) }

	reset := authRequest(t, handler, "POST", "/auth/password-reset/confirm", map[string]string{
		"token": rawToken, "password": "new-password-12345",
	}, "")
	if reset.Code != http.StatusOK { t.Fatalf("reset: %d %s", reset.Code, reset.Body.String()) }

	me := authRequest(t, handler, "GET", "/auth/me", nil, created.Token)
	if me.Code != http.StatusUnauthorized { t.Fatalf("old session should be revoked, got %d", me.Code) }

	reuse := authRequest(t, handler, "POST", "/auth/password-reset/confirm", map[string]string{
		"token": rawToken, "password": "another-password-123",
	}, "")
	if reuse.Code != http.StatusBadRequest { t.Fatalf("reused token should fail, got %d", reuse.Code) }

	oldLogin := authRequest(t, handler, "POST", "/auth/login", map[string]string{
		"email": "reset@example.test", "password": "original-password-123",
	}, "")
	if oldLogin.Code != http.StatusUnauthorized { t.Fatalf("old password should fail, got %d", oldLogin.Code) }
	newLogin := authRequest(t, handler, "POST", "/auth/login", map[string]string{
		"email": "reset@example.test", "password": "new-password-12345",
	}, "")
	if newLogin.Code != http.StatusOK { t.Fatalf("new password should work, got %d %s", newLogin.Code, newLogin.Body.String()) }

	var remaining int
	if err := db.QueryRow(`SELECT COUNT(*) FROM password_reset_tokens WHERE user_id=?`, created.User.UserID).Scan(&remaining); err != nil && err != sql.ErrNoRows { t.Fatal(err) }
	if remaining != 0 { t.Fatalf("expected consumed reset token, found %d", remaining) }
}
