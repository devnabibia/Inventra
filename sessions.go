package main

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

type userSession struct {
	ID        int64  `json:"id"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	Current   bool   `json:"current"`
}

// listSessions returns only sessions belonging to the authenticated user and
// the currently selected business. Raw bearer tokens are never returned.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil {
		return err
	}
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	currentHash := tokenHash(token)
	rows, err := s.db.Query(`SELECT id, created_at, expires_at, token_hash
		FROM sessions
		WHERE user_id = ? AND tenant_id = ? AND expires_at > ?
		ORDER BY id DESC`, identity.UserID, identity.TenantID, ts(time.Now().UTC()))
	if err != nil {
		return err
	}
	defer rows.Close()
	out := make([]userSession, 0)
	for rows.Next() {
		var item userSession
		var storedHash string
		if err := rows.Scan(&item.ID, &item.CreatedAt, &item.ExpiresAt, &storedHash); err != nil {
			return err
		}
		item.Current = storedHash == currentHash
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, out)
}

// revokeSession revokes one of the caller's own sessions in the active tenant.
// It cannot revoke another user's session or a session from another tenant.
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil {
		return err
	}
	sessionID, err := strconv.ParseInt(r.PathValue("sessionID"), 10, 64)
	if err != nil || sessionID < 1 {
		return errf(http.StatusBadRequest, "invalid session ID")
	}
	result, err := s.db.Exec(`DELETE FROM sessions
		WHERE id = ? AND user_id = ? AND tenant_id = ?`,
		sessionID, identity.UserID, identity.TenantID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return errf(http.StatusNotFound, "session not found")
	}
	if _, err := s.db.Exec(`INSERT INTO audit_events
		(tenant_id, actor_user_id, action, method, path, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		identity.TenantID, identity.UserID, "revoke session", http.MethodDelete,
		r.URL.Path, http.StatusNoContent, ts(time.Now().UTC())); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
