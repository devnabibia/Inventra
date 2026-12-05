package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func authRequest(t *testing.T, handler http.Handler, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil { data, _ = json.Marshal(body) }
	req := httptest.NewRequest(method,path,bytes.NewReader(data))
	if body != nil { req.Header.Set("Content-Type","application/json") }
	if token != "" { req.Header.Set("Authorization","Bearer "+token) }
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec,req)
	return rec
}

func TestTenantRegistrationLoginAndSessionRevocation(t *testing.T) {
	db,err := openDB(filepath.Join(t.TempDir(),"auth.db")); if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db,"").routes()

	reg := authRequest(t,handler,"POST","/auth/register",map[string]string{
		"business_name":"Nabibia Stores","full_name":"Dennis Nangendo",
		"email":"dennis@example.test","password":"correct-horse-battery",
	},"")
	if reg.Code != http.StatusCreated { t.Fatalf("register status=%d body=%s",reg.Code,reg.Body.String()) }
	var created struct {
		Token string `json:"token"`
		User authIdentity `json:"user"`
	}
	if err := json.Unmarshal(reg.Body.Bytes(),&created); err != nil { t.Fatal(err) }
	if len(created.Token) != 64 || created.User.Role != "owner" || created.User.TenantID < 1 {
		t.Fatalf("unexpected registration response: %+v",created)
	}
	var storedHash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE email=?`,"dennis@example.test").Scan(&storedHash); err != nil { t.Fatal(err) }
	if storedHash == "correct-horse-battery" || !verifyPassword(storedHash,"correct-horse-battery") {
		t.Fatal("password was not stored as a verifiable one-way hash")
	}

	duplicate := authRequest(t,handler,"POST","/auth/register",map[string]string{
		"business_name":"Other","full_name":"Other","email":"DENNIS@example.test","password":"correct-horse-battery",
	},"")
	if duplicate.Code != http.StatusConflict { t.Fatalf("duplicate registration status=%d",duplicate.Code) }

	me := authRequest(t,handler,"GET","/auth/me",nil,created.Token)
	if me.Code != http.StatusOK { t.Fatalf("me status=%d body=%s",me.Code,me.Body.String()) }

	badLogin := authRequest(t,handler,"POST","/auth/login",map[string]string{"email":"dennis@example.test","password":"wrong-password"},"")
	if badLogin.Code != http.StatusUnauthorized { t.Fatalf("bad login status=%d",badLogin.Code) }
	login := authRequest(t,handler,"POST","/auth/login",map[string]string{"email":"DENNIS@example.test","password":"correct-horse-battery"},"")
	if login.Code != http.StatusOK { t.Fatalf("login status=%d body=%s",login.Code,login.Body.String()) }

	logout := authRequest(t,handler,"POST","/auth/logout",nil,created.Token)
	if logout.Code != http.StatusNoContent { t.Fatalf("logout status=%d body=%s",logout.Code,logout.Body.String()) }
	revoked := authRequest(t,handler,"GET","/auth/me",nil,created.Token)
	if revoked.Code != http.StatusUnauthorized { t.Fatalf("revoked session status=%d",revoked.Code) }
}

func TestAuthRoutesDoNotRequireLegacyAPIKey(t *testing.T) {
	db,err := openDB(filepath.Join(t.TempDir(),"auth-key.db")); if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db,"a-legacy-api-key-that-is-required-for-inventory").routes()
	resp := authRequest(t,handler,"POST","/auth/register",map[string]string{
		"business_name":"Test","full_name":"Test User","email":"test@example.test","password":"a-long-test-password",
	},"")
	if resp.Code != http.StatusCreated { t.Fatalf("auth registration should not require legacy API key: %d %s",resp.Code,resp.Body.String()) }
	inventory := httptest.NewRequest("GET","/branches",nil)
	inventoryResp := httptest.NewRecorder()
	handler.ServeHTTP(inventoryResp,inventory)
	if inventoryResp.Code != http.StatusUnauthorized { t.Fatalf("inventory endpoint without API key status=%d",inventoryResp.Code) }
}

func TestAuthAttemptLimiterCapsRequestsPerIP(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "rate-limit.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	s := newServer(db, "")
	req := httptest.NewRequest("POST", "/auth/login", nil)
	req.RemoteAddr = "203.0.113.8:4321"
	for i := 0; i < 10; i++ {
		if !s.allowAuthAttempt(req, 10) { t.Fatalf("attempt %d unexpectedly limited", i+1) }
	}
	if s.allowAuthAttempt(req, 10) { t.Fatal("11th login attempt should be rate limited") }
	req.RemoteAddr = "203.0.113.9:4321"
	if !s.allowAuthAttempt(req, 10) { t.Fatal("a separate client IP should have its own window") }
}
