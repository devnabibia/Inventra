package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestSubscriptionLifecycleGraceAndExpiry(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "subscription-lifecycle.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := authRequest(t, handler, http.MethodPost, "/auth/register", map[string]string{
		"business_name": "Lifecycle Business", "full_name": "Lifecycle Owner",
		"email": "lifecycle@example.test", "password": "long-test-password-123",
	}, "")
	if register.Code != http.StatusCreated { t.Fatalf("register: %d %s", register.Code, register.Body.String()) }
	var auth struct { Token string `json:"token"`; User authIdentity `json:"user"` }
	if err := json.Unmarshal(register.Body.Bytes(), &auth); err != nil { t.Fatal(err) }

	now := time.Now().UTC()
	renewal := ts(now.Add(-3 * 24 * time.Hour))
	_, err = db.Exec(`INSERT INTO platform_subscriptions(tenant_id,plan_slug,status,amount_kes,starts_at,renews_at,created_at,updated_at)
		VALUES(?, 'starter', 'active', 500, ?, ?, ?, ?)`,
		auth.User.TenantID, ts(now.AddDate(0,-1,0)), renewal, ts(now), ts(now))
	if err != nil { t.Fatal(err) }

	// A tenant inside the grace period retains access but is marked past_due.
	branches := authRequest(t, handler, http.MethodGet, "/branches", nil, auth.Token)
	if branches.Code != http.StatusOK { t.Fatalf("grace-period access: %d %s", branches.Code, branches.Body.String()) }
	var status string
	if err := db.QueryRow("SELECT status FROM platform_subscriptions WHERE tenant_id=?", auth.User.TenantID).Scan(&status); err != nil { t.Fatal(err) }
	if status != "past_due" { t.Fatalf("expected past_due during grace period, got %q", status) }

	// Once the seven-day grace period ends, operational routes are blocked.
	expiredAt := now.Add(-8 * 24 * time.Hour)
	if _, err := db.Exec("UPDATE platform_subscriptions SET renews_at=?,status='active' WHERE tenant_id=?", ts(expiredAt), auth.User.TenantID); err != nil { t.Fatal(err) }
	blocked := authRequest(t, handler, http.MethodGet, "/branches", nil, auth.Token)
	if blocked.Code != http.StatusPaymentRequired { t.Fatalf("expired subscription should require payment: %d %s", blocked.Code, blocked.Body.String()) }

	// Billing remains reachable so the owner can renew.
	billing := authRequest(t, handler, http.MethodGet, "/billing/subscription", nil, auth.Token)
	if billing.Code != http.StatusOK { t.Fatalf("billing should remain accessible: %d %s", billing.Code, billing.Body.String()) }
	var subscription map[string]any
	if err := json.Unmarshal(billing.Body.Bytes(), &subscription); err != nil { t.Fatal(err) }
	if subscription["status"] != "expired" { t.Fatalf("expected expired billing status, got %+v", subscription) }
}
