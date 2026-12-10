package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
)

func platformAdminEmailAllowed(email string) bool {
	email = strings.TrimSpace(email)
	if email == "" { return false }
	for _, allowed := range splitCSV(os.Getenv("PLATFORM_ADMIN_EMAILS")) {
		if strings.EqualFold(email, allowed) { return true }
	}
	return false
}

// Platform access requires an active bearer session and a server-side email
// allowlist. Business roles and client-side state never grant these privileges.
func (s *Server) requirePlatformAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, err := s.identityFromRequest(r)
		if err != nil {
			_ = writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a valid bearer session is required"})
			return
		}
		if !platformAdminEmailAllowed(identity.Email) {
			_ = writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform administrator access is required"})
			return
		}
		next(w, r)
	}
}

func (s *Server) platformAdminMe(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	if !platformAdminEmailAllowed(identity.Email) { return errf(http.StatusForbidden, "platform administrator access is required") }
	return writeJSON(w, http.StatusOK, map[string]any{"platform_admin": true, "user_id": identity.UserID, "email": identity.Email})
}

func (s *Server) platformAdminOverview(w http.ResponseWriter, r *http.Request) error {
	var businesses, users, activeUsers, memberships, activeBusinesses, suspendedBusinesses int64
	queries := []struct { query string; dest *int64 }{
		{"SELECT COUNT(*) FROM tenants", &businesses},
		{"SELECT COUNT(*) FROM users", &users},
		{"SELECT COUNT(*) FROM users WHERE is_active=1", &activeUsers},
		{"SELECT COUNT(*) FROM memberships", &memberships},
		{"SELECT COUNT(*) FROM tenants t LEFT JOIN platform_tenant_status p ON p.tenant_id=t.id WHERE COALESCE(p.status,'active')='active'", &activeBusinesses},
		{"SELECT COUNT(*) FROM tenants t JOIN platform_tenant_status p ON p.tenant_id=t.id WHERE p.status='suspended'", &suspendedBusinesses},
	}
	for _, item := range queries {
		if err := s.db.QueryRow(item.query).Scan(item.dest); err != nil { return err }
	}
	return writeJSON(w, http.StatusOK, map[string]any{
		"businesses": businesses, "users": users, "active_users": activeUsers,
		"inactive_users": users-activeUsers, "memberships": memberships,
		"active_businesses": activeBusinesses, "suspended_businesses": suspendedBusinesses,
	})
}

func (s *Server) platformAdminBusinesses(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Query("SELECT t.id,t.name,t.slug,t.created_at,COUNT(m.id),COALESCE(SUM(CASE WHEN m.role='owner' THEN 1 ELSE 0 END),0),COALESCE(p.status,?) FROM tenants t LEFT JOIN memberships m ON m.tenant_id=t.id LEFT JOIN platform_tenant_status p ON p.tenant_id=t.id GROUP BY t.id,t.name,t.slug,t.created_at,p.status ORDER BY t.id DESC", "active")
	if err != nil { return err }
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, members, owners int64
		var name, slug, createdAt, status string
		if err := rows.Scan(&id, &name, &slug, &createdAt, &members, &owners, &status); err != nil { return err }
		out = append(out, map[string]any{"id":id,"name":name,"slug":slug,"created_at":createdAt,"members":members,"owners":owners,"status":status})
	}
	if err := rows.Err(); err != nil { return err }
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) platformAdminUsers(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.db.Query("SELECT u.id,u.email,u.full_name,u.is_active,u.created_at,COUNT(m.id) FROM users u LEFT JOIN memberships m ON m.user_id=u.id GROUP BY u.id,u.email,u.full_name,u.is_active,u.created_at ORDER BY u.id DESC")
	if err != nil { return err }
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var id, active, businessCount int64
		var email, fullName, createdAt string
		if err := rows.Scan(&id, &email, &fullName, &active, &createdAt, &businessCount); err != nil { return err }
		out = append(out, map[string]any{"id":id,"email":email,"full_name":fullName,"is_active":active==1,"created_at":createdAt,"business_count":businessCount})
	}
	if err := rows.Err(); err != nil { return err }
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) platformAdminSetUserStatus(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	userID, err := strconv.ParseInt(r.PathValue("userID"), 10, 64)
	if err != nil || userID < 1 { return errf(http.StatusBadRequest, "a valid user ID is required") }
	if userID == identity.UserID { return errf(http.StatusConflict, "you cannot deactivate your own platform administrator account") }
	var in struct { Active *bool `json:"is_active"` }
	if err := decode(w, r, &in); err != nil { return err }
	if in.Active == nil { return errf(http.StatusUnprocessableEntity, "is_active must be true or false") }
	err = withTx(s.db, func(tx dbtx) error {
		var exists int64
		if err := tx.QueryRow("SELECT id FROM users WHERE id=?", userID).Scan(&exists); err != nil { return err }
		active := 0
		if *in.Active { active = 1 }
		if _, err := tx.Exec("UPDATE users SET is_active=? WHERE id=?", active, userID); err != nil { return err }
		if !*in.Active {
			if _, err := tx.Exec("DELETE FROM sessions WHERE user_id=?", userID); err != nil { return err }
		}
		return nil
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no rows") { return errf(http.StatusNotFound, "user not found") }
		return fmt.Errorf("update user status: %w", err)
	}
	message := "User account activated."
	if !*in.Active { message = "User account deactivated and sessions revoked." }
	return writeJSON(w, http.StatusOK, map[string]any{"user_id":userID,"is_active":*in.Active,"message":message})
}


// platformAdminRuntime reports safe configuration state only. Secret values,
// database URLs and API keys are never returned to the browser.
func (s *Server) platformAdminRuntime(w http.ResponseWriter, r *http.Request) error {
	appEnv := strings.TrimSpace(os.Getenv("APP_ENV"))
	if appEnv == "" { appEnv = "not set" }
	databaseMode := "SQLite"
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" { databaseMode = "PostgreSQL" }
	resendConfigured := strings.TrimSpace(os.Getenv("RESEND_API_KEY")) != "" && strings.TrimSpace(os.Getenv("RESEND_FROM")) != ""
	resetConfigured := resendConfigured && strings.TrimSpace(os.Getenv("RESET_PASSWORD_URL")) != ""
	adminAllowlistConfigured := len(splitCSV(os.Getenv("PLATFORM_ADMIN_EMAILS"))) > 0
	return writeJSON(w, http.StatusOK, map[string]any{
		"app_environment": appEnv,
		"database_mode": databaseMode,
		"database_url_configured": databaseMode == "PostgreSQL",
		"resend_configured": resendConfigured,
		"password_reset_configured": resetConfigured,
		"platform_admin_allowlist_configured": adminAllowlistConfigured,
		"api_key_configured": strings.TrimSpace(os.Getenv("API_KEY")) != "",
	})
}
