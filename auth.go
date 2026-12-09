package main

import (
	"database/sql"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/mail"
	"net"
	"strings"
	"time"
)

const passwordIterations = 310000
const sessionLifetime = 30 * 24 * time.Hour

type authIdentity struct {
	UserID   int64  `json:"user_id"`
	TenantID int64  `json:"tenant_id"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	Role     string `json:"role"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil { return "", err }
	return hex.EncodeToString(b), nil
}

// pbkdf2SHA256 implements PBKDF2-HMAC-SHA256 (RFC 8018).
func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	out := make([]byte, 0, keyLen)
	for block := uint32(1); len(out) < keyLen; block++ {
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		_, _ = mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			mac = hmac.New(sha256.New, password)
			_, _ = mac.Write(u)
			u = mac.Sum(nil)
			for j := range t { t[j] ^= u[j] }
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil { return "", err }
	dk := pbkdf2SHA256([]byte(password), salt, passwordIterations, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", passwordIterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(dk)), nil
}

func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" { return false }
	var iterations int
	if _, err := fmt.Sscanf(parts[1], "%d", &iterations); err != nil || iterations < 100000 || iterations > 1000000 { return false }
	salt, err := base64.RawStdEncoding.DecodeString(parts[2]); if err != nil || len(salt) < 16 { return false }
	want, err := base64.RawStdEncoding.DecodeString(parts[3]); if err != nil || len(want) != 32 { return false }
	got := pbkdf2SHA256([]byte(password), salt, iterations, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type authAttemptWindow struct {
	started time.Time
	count int
}

func (s *Server) allowAuthAttempt(r *http.Request, limit int) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil { host = r.RemoteAddr }
	if host == "" { host = "unknown" }
	now := time.Now()
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.authAttempts == nil { s.authAttempts = make(map[string]authAttemptWindow) }
	// Bound memory use and discard expired windows opportunistically.
	if len(s.authAttempts) > 10000 {
		for ip, window := range s.authAttempts {
			if now.Sub(window.started) >= 15*time.Minute { delete(s.authAttempts, ip) }
		}
	}
	window := s.authAttempts[host]
	if window.started.IsZero() || now.Sub(window.started) >= 15*time.Minute {
		window = authAttemptWindow{started: now}
	}
	if window.count >= limit {
		s.authAttempts[host] = window
		return false
	}
	window.count++
	s.authAttempts[host] = window
	return true
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) error {
	if !s.allowAuthAttempt(r, 5) { return errf(http.StatusTooManyRequests, "too many registration attempts; try again later") }
	var in struct {
		BusinessName string `json:"business_name"`
		FullName string `json:"full_name"`
		Email string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(w, r, &in); err != nil { return err }
	in.BusinessName, in.FullName, in.Email = strings.TrimSpace(in.BusinessName), strings.TrimSpace(in.FullName), strings.ToLower(strings.TrimSpace(in.Email))
	if in.BusinessName == "" || len(in.BusinessName) > 100 { return errf(422, "business_name is required (max 100 characters)") }
	if in.FullName == "" || len(in.FullName) > 100 { return errf(422, "full_name is required (max 100 characters)") }
	if _, err := mail.ParseAddress(in.Email); err != nil || len(in.Email) > 254 { return errf(422, "a valid email is required") }
	if len(in.Password) < 10 || len(in.Password) > 128 { return errf(422, "password must be between 10 and 128 characters") }

	passwordHash, err := hashPassword(in.Password); if err != nil { return err }
	slug, err := randomHex(12); if err != nil { return err }
	token, err := randomHex(32); if err != nil { return err }
	expires := ts(time.Now().UTC().Add(sessionLifetime))

	var identity authIdentity
	err = withTx(s.db, func(tx dbtx) error {
		userID, err := insertID(tx, databaseDialect(tx), `INSERT INTO users(email,password_hash,full_name) VALUES(?,?,?)`, in.Email, passwordHash, in.FullName)
		if err != nil { return err }
		tenantID, err := insertID(tx, databaseDialect(tx), `INSERT INTO tenants(name,slug) VALUES(?,?)`, in.BusinessName, slug)
		if err != nil { return err }
		if _, err = tx.Exec(`INSERT INTO memberships(tenant_id,user_id,role) VALUES(?,?,'owner')`, tenantID, userID); err != nil { return err }
		if _, err = tx.Exec(`INSERT INTO sessions(user_id,tenant_id,token_hash,expires_at) VALUES(?,?,?,?)`, userID, tenantID, tokenHash(token), expires); err != nil { return err }
		identity = authIdentity{UserID:userID,TenantID:tenantID,Email:in.Email,FullName:in.FullName,Role:"owner"}
		return nil
	})
	if err != nil { return err }
	return writeJSON(w, http.StatusCreated, map[string]any{"token":token,"token_type":"Bearer","expires_at":expires,"user":identity})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	if !s.allowAuthAttempt(r, 10) { return errf(http.StatusTooManyRequests, "too many login attempts; try again later") }
	var in struct { Email string `json:"email"`; Password string `json:"password"`; TenantID int64 `json:"tenant_id"` }
	if err := decode(w,r,&in); err != nil { return err }
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	var userID int64
	var passwordHash, fullName string
	var active int
	err := s.db.QueryRow(`SELECT id,password_hash,full_name,is_active FROM users WHERE email=?`,in.Email).Scan(&userID,&passwordHash,&fullName,&active)
	if err != nil || active != 1 || !verifyPassword(passwordHash,in.Password) { _ = s.recordFailedLogin(in.Email, r.RemoteAddr); return errf(http.StatusUnauthorized,"invalid email or password") }
	var identity authIdentity
	if in.TenantID > 0 {
		err = s.db.QueryRow(`SELECT m.tenant_id,m.role FROM memberships m WHERE m.user_id=? AND m.tenant_id=?`,userID,in.TenantID).Scan(&identity.TenantID,&identity.Role)
	} else {
		err = s.db.QueryRow(`SELECT m.tenant_id,m.role FROM memberships m WHERE m.user_id=? ORDER BY m.id LIMIT 1`,userID).Scan(&identity.TenantID,&identity.Role)
	}
	if err != nil { return errf(http.StatusForbidden,"user has no active business membership") }
	token, err := randomHex(32); if err != nil { return err }
	expires := ts(time.Now().UTC().Add(sessionLifetime))
	if _, err := s.db.Exec(`INSERT INTO sessions(user_id,tenant_id,token_hash,expires_at) VALUES(?,?,?,?)`,userID,identity.TenantID,tokenHash(token),expires); err != nil { return err }
	identity.UserID, identity.Email, identity.FullName = userID,in.Email,fullName
	return writeJSON(w,http.StatusOK,map[string]any{"token":token,"token_type":"Bearer","expires_at":expires,"user":identity})
}

func (s *Server) identityFromRequest(r *http.Request) (*authIdentity, error) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header,"Bearer ") { return nil, errf(http.StatusUnauthorized,"missing bearer token") }
	token := strings.TrimSpace(strings.TrimPrefix(header,"Bearer "))
	if len(token) != 64 { return nil, errf(http.StatusUnauthorized,"invalid or expired session") }
	var identity authIdentity
	err := s.db.QueryRow(`SELECT u.id,m.tenant_id,u.email,u.full_name,m.role
		FROM sessions se JOIN users u ON u.id=se.user_id
		JOIN memberships m ON m.user_id=u.id AND m.tenant_id=se.tenant_id
		WHERE se.token_hash=? AND se.expires_at>? AND u.is_active=1`,tokenHash(token),ts(time.Now().UTC())).Scan(
		&identity.UserID,&identity.TenantID,&identity.Email,&identity.FullName,&identity.Role)
	if err != nil { return nil, errf(http.StatusUnauthorized,"invalid or expired session") }
	if !platformAdminEmailAllowed(identity.Email) {
		var tenantStatus string
		statusErr := s.db.QueryRow(`SELECT status FROM platform_tenant_status WHERE tenant_id=?`, identity.TenantID).Scan(&tenantStatus)
		if statusErr == nil && tenantStatus == "suspended" { return nil, errf(http.StatusForbidden, "this business workspace is suspended; contact Inventra support") }
		if statusErr != nil && statusErr != sql.ErrNoRows { return nil, statusErr }
	}
	return &identity,nil
}

func (s *Server) listMemberships(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	rows, err := s.db.Query(`SELECT t.id,t.name,m.role
		FROM memberships m JOIN tenants t ON t.id=m.tenant_id
		WHERE m.user_id=? ORDER BY t.name`, identity.UserID)
	if err != nil { return err }
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var tenantID int64
		var name, role string
		if err := rows.Scan(&tenantID, &name, &role); err != nil { return err }
		out = append(out, map[string]any{"tenant_id": tenantID, "business_name": name, "role": role, "current": tenantID == identity.TenantID})
	}
	if err := rows.Err(); err != nil { return err }
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) switchMembership(w http.ResponseWriter, r *http.Request) error {
	identity, err := s.identityFromRequest(r)
	if err != nil { return err }
	var in struct { TenantID int64 `json:"tenant_id"` }
	if err := decode(w, r, &in); err != nil { return err }
	if in.TenantID < 1 { return errf(422, "tenant_id must be a positive integer") }
	var role string
	err = s.db.QueryRow(`SELECT role FROM memberships WHERE user_id=? AND tenant_id=?`, identity.UserID, in.TenantID).Scan(&role)
	if err == sql.ErrNoRows { return errf(http.StatusForbidden, "you do not belong to that business") }
	if err != nil { return err }
	token, err := randomHex(32)
	if err != nil { return err }
	expires := ts(time.Now().UTC().Add(sessionLifetime))
	if _, err := s.db.Exec(`INSERT INTO sessions(user_id,tenant_id,token_hash,expires_at) VALUES(?,?,?,?)`,
		identity.UserID, in.TenantID, tokenHash(token), expires); err != nil { return err }
	var businessName string
	if err := s.db.QueryRow(`SELECT name FROM tenants WHERE id=?`, in.TenantID).Scan(&businessName); err != nil { return err }
	identity.TenantID, identity.Role = in.TenantID, role
	return writeJSON(w, http.StatusOK, map[string]any{
		"token": token, "token_type": "Bearer", "expires_at": expires,
		"user": identity, "business_name": businessName,
	})
}

func (s *Server) me(w http.ResponseWriter,r *http.Request) error {
	identity,err := s.identityFromRequest(r); if err != nil { return err }
	return writeJSON(w,http.StatusOK,identity)
}

func (s *Server) logout(w http.ResponseWriter,r *http.Request) error {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header,"Bearer ") { return errf(http.StatusUnauthorized,"missing bearer token") }
	token := strings.TrimSpace(strings.TrimPrefix(header,"Bearer "))
	if len(token) != 64 { return errf(http.StatusUnauthorized,"invalid session") }
	res,err := s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`,tokenHash(token)); if err != nil { return err }
	n,_ := res.RowsAffected(); if n == 0 { return errf(http.StatusUnauthorized,"invalid or expired session") }
	w.WriteHeader(http.StatusNoContent)
	return nil
}
