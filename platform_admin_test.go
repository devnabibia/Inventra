package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestPlatformAdminIsSeparateFromBusinessOwnerAndCanManageUsers(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "platform-admin.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	t.Setenv("PLATFORM_ADMIN_EMAILS", "platform@example.test")
	handler := newServer(db, "").routes()
	register := func(email, business string) string {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name":business,"full_name":business+" Owner","email":email,"password":"long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register %s: %d %s", email, resp.Code, resp.Body.String()) }
		var payload struct { Token string `json:"token"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil { t.Fatal(err) }
		return payload.Token
	}
	adminToken := register("platform@example.test", "Platform Admin Business")
	customerToken := register("customer@example.test", "Customer Business")
	denied := authRequest(t, handler, "GET", "/platform/overview", nil, customerToken)
	if denied.Code != http.StatusForbidden { t.Fatalf("ordinary owner must not access platform admin: %d %s", denied.Code, denied.Body.String()) }
	overview := authRequest(t, handler, "GET", "/platform/overview", nil, adminToken)
	if overview.Code != http.StatusOK { t.Fatalf("platform overview: %d %s", overview.Code, overview.Body.String()) }
	var counts map[string]int64
	if err := json.Unmarshal(overview.Body.Bytes(), &counts); err != nil { t.Fatal(err) }
	if counts["businesses"] < 2 || counts["users"] != 2 { t.Fatalf("unexpected global counts: %+v", counts) }
	deactivate := authRequest(t, handler, "PATCH", "/platform/users/2/status", map[string]bool{"is_active":false}, adminToken)
	if deactivate.Code != http.StatusOK { t.Fatalf("deactivate user: %d %s", deactivate.Code, deactivate.Body.String()) }
	login := authRequest(t, handler, "POST", "/auth/login", map[string]string{"email":"customer@example.test","password":"long-test-password-123"}, "")
	if login.Code != http.StatusUnauthorized { t.Fatalf("deactivated user should not log in: %d", login.Code) }
	selfDeactivate := authRequest(t, handler, "PATCH", "/platform/users/1/status", map[string]bool{"is_active":false}, adminToken)
	if selfDeactivate.Code != http.StatusConflict { t.Fatalf("platform admin must not deactivate own account: %d", selfDeactivate.Code) }
}

func TestPlatformAdminRequiresServerAllowlist(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "platform-admin-deny.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	t.Setenv("PLATFORM_ADMIN_EMAILS", "")
	handler := newServer(db, "").routes()
	resp := authRequest(t, handler, "GET", "/platform/me", nil, "")
	if resp.Code != http.StatusUnauthorized { t.Fatalf("missing bearer token status=%d", resp.Code) }
	register := authRequest(t, handler, "POST", "/auth/register", map[string]string{"business_name":"Test","full_name":"Test Owner","email":"ordinary@example.test","password":"long-test-password-123"}, "")
	if register.Code != http.StatusCreated { t.Fatalf("register ordinary user: %d %s", register.Code, register.Body.String()) }
	var payload struct { Token string `json:"token"` }
	if err := json.Unmarshal(register.Body.Bytes(), &payload); err != nil { t.Fatal(err) }
	denied := authRequest(t, handler, "GET", "/platform/me", nil, payload.Token)
	if denied.Code != http.StatusForbidden { t.Fatalf("user without allowlist must be denied: %d", denied.Code) }
}
