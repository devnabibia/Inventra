package main

import (
	"database/sql"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type auditEvent struct {
	ID        int64  `json:"id"`
	ActorID   *int64 `json:"actor_user_id"`
	Action    string `json:"action"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Status    int    `json:"status"`
	CreatedAt string `json:"created_at"`
}

type auditResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *auditResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

// auditMW records successful state-changing API requests. It deliberately
// stores route paths and outcome only: request bodies may contain credentials,
// customer information, or other sensitive business data.
func (s *Server) auditMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead ||
			r.Method == http.MethodOptions || strings.HasPrefix(r.URL.Path, "/auth/") {
			next.ServeHTTP(w, r)
			return
		}

		recorder := &auditResponseWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}

		identity, ok := r.Context().Value(requestIdentityKey{}).(authIdentity)
		if !ok || identity.TenantID < 1 {
			return
		}
		var actor any
		if identity.UserID > 0 {
			actor = identity.UserID
		}
		action := strings.ToLower(r.Method) + " " + r.URL.Path
		_, err := s.db.Exec(`INSERT INTO audit_events
			(tenant_id, actor_user_id, action, method, path, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			identity.TenantID, actor, action, r.Method, r.URL.Path, status, ts(time.Now()))
		if err != nil {
			log.Printf("AUDIT write failed for tenant %d: %v", identity.TenantID, err)
		}
	})
}

func (s *Server) listAuditEvents(w http.ResponseWriter, r *http.Request) error {
	p := newParams(r)
	limit, offset := p.page(50, 200)
	if p.err != nil {
		return p.err
	}
	rows, err := s.db.Query(`SELECT id, actor_user_id, action, method, path, status, created_at
		FROM audit_events WHERE tenant_id = ? ORDER BY id DESC LIMIT ? OFFSET ?`,
		tenantIDFromRequest(r), limit, offset)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := make([]auditEvent, 0)
	for rows.Next() {
		var event auditEvent
		var actor sql.NullInt64
		if err := rows.Scan(&event.ID, &actor, &event.Action, &event.Method,
			&event.Path, &event.Status, &event.CreatedAt); err != nil {
			return err
		}
		if actor.Valid {
			id := actor.Int64
			event.ActorID = &id
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("X-Total-Returned", strconv.Itoa(len(out)))
	return writeJSON(w, http.StatusOK, out)
}
