package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"bytes"
	"io"
	"fmt"
	"net"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strings"
	"time"
)

const passwordResetLifetime = 30 * time.Minute

func ensurePasswordResetSchema(db *database) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS password_reset_tokens (
		token_hash TEXT PRIMARY KEY,
		user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		expires_at TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`)
	if err != nil { return err }
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_password_reset_user ON password_reset_tokens(user_id, expires_at)`)
	if err != nil { return err }
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS password_reset_requests (
		request_key TEXT PRIMARY KEY,
		email_hash TEXT NOT NULL,
		ip_hash TEXT NOT NULL,
		requested_at TEXT NOT NULL
	)`)
	if err != nil { return err }
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_password_reset_requests_email ON password_reset_requests(email_hash, requested_at)`)
	if err != nil { return err }
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_password_reset_requests_ip ON password_reset_requests(ip_hash, requested_at)`)
	return err
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func clientIP(r *http.Request) string {
	// Render's edge proxy appends the connecting client address to this chain.
	// Use the last value rather than a caller-controlled first entry.
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		candidate := strings.TrimSpace(parts[len(parts)-1])
		if ip := net.ParseIP(candidate); ip != nil { return ip.String() }
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" { return host }
	return r.RemoteAddr
}

func (s *Server) requestPasswordReset(w http.ResponseWriter, r *http.Request) error {
	var in struct { Email string `json:"email"` }
	if err := decode(w, r, &in); err != nil { return err }
	email := strings.ToLower(strings.TrimSpace(in.Email))
	parsedEmail, parseErr := mail.ParseAddress(email)
	if parseErr != nil || parsedEmail.Address != email || len(email) > 254 {
		return errf(http.StatusUnprocessableEntity, "enter a valid email address")
	}
	now := time.Now().UTC()
	emailHash, ipHash := sha256Hex(email), sha256Hex(clientIP(r))
	requestKey, err := randomHex(16)
	if err != nil { return err }
	var userID int64
	userErr := s.db.QueryRow(`SELECT id FROM users WHERE email=? AND is_active=1`, email).Scan(&userID)
	if userErr != nil && userErr != sql.ErrNoRows { return userErr }

	resetToken := ""
	err = withTx(s.db, func(tx dbtx) error {
		var emailCount, ipCount int
		if _, err := tx.Exec(`DELETE FROM password_reset_requests WHERE requested_at<?`, ts(now.Add(-24*time.Hour))); err != nil { return err }
		cutoff := ts(now.Add(-15 * time.Minute))
		if err := tx.QueryRow(`SELECT COUNT(*) FROM password_reset_requests WHERE email_hash=? AND requested_at>?`, emailHash, cutoff).Scan(&emailCount); err != nil { return err }
		if err := tx.QueryRow(`SELECT COUNT(*) FROM password_reset_requests WHERE ip_hash=? AND requested_at>?`, ipHash, cutoff).Scan(&ipCount); err != nil { return err }
		if emailCount >= 3 || ipCount >= 10 { return nil }
		if _, err := tx.Exec(`INSERT INTO password_reset_requests(request_key,email_hash,ip_hash,requested_at) VALUES(?,?,?,?)`, requestKey,emailHash,ipHash,ts(now)); err != nil { return err }
		if userErr == nil {
			if databaseDialect(tx) == "postgres" {
				var lockedID int64
				if err := tx.QueryRow(`SELECT id FROM users WHERE id=? FOR UPDATE`, userID).Scan(&lockedID); err != nil { return err }
			}
			if _, err := tx.Exec(`DELETE FROM password_reset_tokens WHERE user_id=?`, userID); err != nil { return err }
			resetToken, err = randomHex(32)
			if err != nil { return err }
			expires := ts(now.Add(passwordResetLifetime))
			if _, err := tx.Exec(`INSERT INTO password_reset_tokens(token_hash,user_id,expires_at,created_at) VALUES(?,?,?,?)`, tokenHash(resetToken),userID,expires,ts(now)); err != nil { return err }
		}
		return nil
	})
	if err != nil { return err }
	if resetToken != "" {
		// Do not expose mail delivery or account existence through the HTTP response.
		go func(to, value string) {
			if err := sendPasswordResetEmail(to, value); err != nil { log.Printf("password reset email delivery failed: %v", err) }
		}(email, resetToken)
	}
	return writeJSON(w, http.StatusAccepted, map[string]string{"message":"If an account exists for that email, a password reset link will be sent shortly."})
}

func sendPasswordResetEmail(recipient, token string) error {
	apiKey := strings.TrimSpace(os.Getenv("RESEND_API_KEY"))
	from := strings.TrimSpace(os.Getenv("RESEND_FROM"))
	baseURL := strings.TrimSpace(os.Getenv("RESET_PASSWORD_URL"))
	if apiKey == "" || from == "" || baseURL == "" {
		return fmt.Errorf("password reset email is not configured: set RESEND_API_KEY, RESEND_FROM and RESET_PASSWORD_URL")
	}
	if strings.ContainsAny(apiKey, "\r\n") {
		return fmt.Errorf("RESEND_API_KEY contains invalid characters")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("RESET_PASSWORD_URL must be an absolute http(s) URL")
	}
	fragment := url.Values{}
	fragment.Set("reset_token", token)
	u.Fragment = fragment.Encode()

	fromAddress, err := mail.ParseAddress(from)
	if err != nil || fromAddress.Address == "" {
		return fmt.Errorf("RESEND_FROM must be a valid verified sender address")
	}
	payload := struct {
		From    string   `json:"from"`
		To      []string `json:"to"`
		Subject string   `json:"subject"`
		Text    string   `json:"text"`
	}{
		From: from,
		To: []string{recipient},
		Subject: "Reset your Inventra password",
		Text: "We received a request to reset your Inventra password.\n\n" +
			"Open this secure, single-use link within 30 minutes:\n" + u.String() +
			"\n\nIf you did not request this, you can ignore this email.\n",
	}
	body, err := json.Marshal(payload)
	if err != nil { return fmt.Errorf("encode password reset email: %w", err) }
	req, err := http.NewRequest(http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil { return fmt.Errorf("create Resend request: %w", err) }
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil { return fmt.Errorf("connect to Resend API: %w", err) }
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if readErr != nil { return fmt.Errorf("read Resend response: %w", readErr) }
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Resend API returned %s: %s", resp.Status, strings.TrimSpace(string(responseBody)))
	}
	return nil
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token string `json:"token"`
		Password string `json:"password"`
	}
	if err := decode(w,r,&in); err != nil { return err }
	in.Token = strings.TrimSpace(in.Token)
	if len(in.Token) != 64 { return errf(http.StatusBadRequest,"reset link is invalid or expired") }
	if len(in.Password) < 10 || len(in.Password) > 128 { return errf(http.StatusUnprocessableEntity,"password must be between 10 and 128 characters") }
	passwordHash, err := hashPassword(in.Password)
	if err != nil { return err }
	now := ts(time.Now().UTC())
	err = withTx(s.db, func(tx dbtx) error {
		var userID int64
		// Deleting with RETURNING makes token consumption atomic: concurrent submissions
		// cannot both pass validation and change the account password.
		if err := tx.QueryRow(`DELETE FROM password_reset_tokens WHERE token_hash=? AND expires_at>? RETURNING user_id`,tokenHash(in.Token),now).Scan(&userID); err != nil {
			if err == sql.ErrNoRows { return errf(http.StatusBadRequest,"reset link is invalid or expired") }
			return err
		}
		result, err := tx.Exec(`UPDATE users SET password_hash=? WHERE id=? AND is_active=1`,passwordHash,userID)
		if err != nil { return err }
		changed, _ := result.RowsAffected()
		if changed != 1 { return errf(http.StatusBadRequest,"reset link is invalid or expired") }
		if _, err := tx.Exec(`DELETE FROM password_reset_tokens WHERE user_id=?`,userID); err != nil { return err }
		if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=?`,userID); err != nil { return err }
		return nil
	})
	if err != nil { return err }
	return writeJSON(w,http.StatusOK,map[string]string{"message":"Password updated. Sign in again with your new password."})
}

