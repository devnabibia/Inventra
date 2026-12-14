package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestPasswordResetRequestDoesNotRevealAccountAndIsRateLimited(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "password-reset-request.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "Recovery Test", "full_name": "Recovery User",
		"email": "known@example.test", "password": "original-password-123",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }

	known := authRequest(t, handler, "POST", "/auth/password-reset/request", map[string]string{"email":"known@example.test"}, "")
	unknown := authRequest(t, handler, "POST", "/auth/password-reset/request", map[string]string{"email":"missing@example.test"}, "")
	if known.Code != http.StatusAccepted || unknown.Code != http.StatusAccepted {
		t.Fatalf("request responses should be identical success statuses: known=%d unknown=%d", known.Code, unknown.Code)
	}
	var knownBody, unknownBody map[string]string
	if err := json.Unmarshal(known.Body.Bytes(), &knownBody); err != nil { t.Fatal(err) }
	if err := json.Unmarshal(unknown.Body.Bytes(), &unknownBody); err != nil { t.Fatal(err) }
	if knownBody["message"] != unknownBody["message"] { t.Fatal("reset response reveals whether the account exists") }

	for i := 0; i < 3; i++ {
		resp := authRequest(t, handler, "POST", "/auth/password-reset/request", map[string]string{"email":"known@example.test"}, "")
		if resp.Code != http.StatusAccepted { t.Fatalf("attempt %d should preserve generic response, got %d", i+2, resp.Code) }
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM password_reset_requests WHERE email_hash=?`, sha256Hex("known@example.test")).Scan(&count); err != nil { t.Fatal(err) }
	if count != 3 { t.Fatalf("expected 3 stored attempts, got %d", count) }
}
