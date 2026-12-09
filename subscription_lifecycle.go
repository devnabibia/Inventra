package main

import (
	"database/sql"
	"net/http"
	"strings"
	"time"
)

const subscriptionGracePeriod = 7 * 24 * time.Hour

type subscriptionLifecycle struct {
	Plan       string
	Status     string
	RenewsAt   string
	GraceEndsAt string
}

// refreshSubscriptionLifecycle advances an overdue paid subscription through
// its seven-day grace period and marks it expired afterwards. It is safe to
// call on every authenticated request and requires no background worker.
func (s *Server) refreshSubscriptionLifecycle(tenantID int64, now time.Time) (subscriptionLifecycle, error) {
	state := subscriptionLifecycle{Plan: "free", Status: "active"}
	err := s.db.QueryRow(`SELECT plan_slug,status,COALESCE(renews_at,'')
		FROM platform_subscriptions WHERE tenant_id=?`, tenantID).Scan(
		&state.Plan, &state.Status, &state.RenewsAt)
	if err == sql.ErrNoRows {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if state.Plan == "free" || state.RenewsAt == "" || state.Status == "pending_payment" {
		return state, nil
	}

	renewsAt, err := time.Parse(tsFmt, state.RenewsAt)
	if err != nil {
		return state, err
	}
	graceEnds := renewsAt.Add(subscriptionGracePeriod)
	state.GraceEndsAt = ts(graceEnds)

	nextStatus := state.Status
	switch {
	case now.UTC().After(graceEnds):
		nextStatus = "expired"
	case now.UTC().After(renewsAt):
		nextStatus = "past_due"
	case state.Status == "past_due" || state.Status == "expired":
		nextStatus = "active"
	}
	if nextStatus != state.Status {
		if _, err := s.db.Exec(`UPDATE platform_subscriptions SET status=?,updated_at=? WHERE tenant_id=?`,
			nextStatus, ts(now), tenantID); err != nil {
			return state, err
		}
		state.Status = nextStatus
	}
	return state, nil
}

func subscriptionPathAllowedDuringExpiry(path string) bool {
	if path == "/auth/me" || path == "/auth/logout" || path == "/auth/memberships" ||
		path == "/auth/switch" || path == "/announcements" ||
		strings.HasPrefix(path, "/billing/") || strings.HasPrefix(path, "/support/") {
		return true
	}
	return false
}

func subscriptionExpiredResponse(w http.ResponseWriter, state subscriptionLifecycle) {
	_ = writeJSON(w, http.StatusPaymentRequired, map[string]any{
		"error": "your subscription has expired; renew your plan to continue using Inventra",
		"plan": state.Plan,
		"status": state.Status,
		"renews_at": state.RenewsAt,
		"grace_ends_at": state.GraceEndsAt,
		"payment_required": true,
	})
}
