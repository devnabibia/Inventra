package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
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


func TestPlatformAdminRuntimeExposesReadinessWithoutSecrets(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "platform-runtime.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	t.Setenv("PLATFORM_ADMIN_EMAILS", "platform@example.test")
	t.Setenv("APP_ENV", "staging")
	t.Setenv("DATABASE_URL", "postgres://private-user:private-password@example.test/private-db")
	t.Setenv("RESEND_API_KEY", "re_test_do_not_expose")
	t.Setenv("RESEND_FROM", "Inventra <no-reply@example.test>")
	t.Setenv("RESET_PASSWORD_URL", "https://example.test/reset")
	t.Setenv("API_KEY", "private-api-key")
	handler := newServer(db, "").routes()
	register := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name":"Platform Admin Business","full_name":"Platform Admin",
		"email":"platform@example.test","password":"long-test-password-123",
	}, "")
	if register.Code != http.StatusCreated { t.Fatalf("register admin: %d %s", register.Code, register.Body.String()) }
	var auth struct { Token string `json:"token"` }
	if err := json.Unmarshal(register.Body.Bytes(), &auth); err != nil { t.Fatal(err) }
	resp := authRequest(t, handler, "GET", "/platform/runtime", nil, auth.Token)
	if resp.Code != http.StatusOK { t.Fatalf("runtime status: %d %s", resp.Code, resp.Body.String()) }
	body := resp.Body.String()
	for _, expected := range []string{\`"app_environment":"staging"\`, \`"database_mode":"PostgreSQL"\`, \`"resend_configured":true\`, \`"password_reset_configured":true\`, \`"platform_admin_allowlist_configured":true\`, \`"api_key_configured":true\`} {
		if !strings.Contains(body, expected) { t.Fatalf("runtime response missing %s: %s", expected, body) }
	}
	for _, secret := range []string{"private-user", "private-password", "re_test_do_not_expose", "private-api-key"} {
		if strings.Contains(body, secret) { t.Fatalf("runtime response leaked a secret value: %s", secret) }
	}
}
