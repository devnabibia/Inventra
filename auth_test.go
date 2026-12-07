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

func TestInventoryRoutesAreIsolatedBetweenRegisteredTenants(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "tenant-isolation.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "legacy-default-key-that-is-long-enough").routes()

	register := func(email, business string) string {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": business + " Owner",
			"email": email, "password": "long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register %s: %d %s", email, resp.Code, resp.Body.String()) }
		var payload struct { Token string `json:"token"`; User authIdentity `json:"user"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil { t.Fatal(err) }
		if payload.Token == "" || payload.User.TenantID <= 1 { t.Fatalf("unexpected tenant identity: %+v", payload.User) }
		return payload.Token
	}
	tokenA := register("owner-a@example.test", "Business A")
	tokenB := register("owner-b@example.test", "Business B")

	create := authRequest(t, handler, "POST", "/branches", map[string]string{"code":"MAIN-A","name":"Business A Main"}, tokenA)
	if create.Code != http.StatusCreated { t.Fatalf("create branch: %d %s", create.Code, create.Body.String()) }
	var branch Branch
	if err := json.Unmarshal(create.Body.Bytes(), &branch); err != nil { t.Fatal(err) }
	productResp := authRequest(t, handler, "POST", "/products", map[string]any{"sku":"TENANT-A-SKU","name":"Tenant A Product","unit_price":12.5,"cost_price":5}, tokenA)
	if productResp.Code != http.StatusCreated { t.Fatalf("create product: %d %s", productResp.Code, productResp.Body.String()) }
	var product Product
	if err := json.Unmarshal(productResp.Body.Bytes(), &product); err != nil { t.Fatal(err) }
	receive := authRequest(t, handler, "POST", "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":10}, tokenA)
	if receive.Code != http.StatusCreated { t.Fatalf("receive stock: %d %s", receive.Code, receive.Body.String()) }
	saleResp := authRequest(t, handler, "POST", "/sales", map[string]any{"branch_id":branch.ID,"items":[]map[string]int64{{"product_id":product.ID,"quantity":2}}}, tokenA)
	if saleResp.Code != http.StatusCreated { t.Fatalf("create sale: %d %s", saleResp.Code, saleResp.Body.String()) }
	var sale Sale
	if err := json.Unmarshal(saleResp.Body.Bytes(), &sale); err != nil { t.Fatal(err) }

	listA := authRequest(t, handler, "GET", "/branches", nil, tokenA)
	if listA.Code != http.StatusOK { t.Fatalf("list A: %d %s", listA.Code, listA.Body.String()) }
	var branchesA []Branch
	if err := json.Unmarshal(listA.Body.Bytes(), &branchesA); err != nil { t.Fatal(err) }
	if len(branchesA) != 1 || branchesA[0].ID != branch.ID { t.Fatalf("tenant A branches: %+v", branchesA) }

	listB := authRequest(t, handler, "GET", "/branches", nil, tokenB)
	if listB.Code != http.StatusOK { t.Fatalf("list B: %d %s", listB.Code, listB.Body.String()) }
	var branchesB []Branch
	if err := json.Unmarshal(listB.Body.Bytes(), &branchesB); err != nil { t.Fatal(err) }
	if len(branchesB) != 0 { t.Fatalf("tenant B saw tenant A branches: %+v", branchesB) }

	productListB := authRequest(t, handler, "GET", "/products", nil, tokenB)
	if productListB.Code != http.StatusOK { t.Fatalf("tenant B products: %d %s", productListB.Code, productListB.Body.String()) }
	var productsB []Product
	if err := json.Unmarshal(productListB.Body.Bytes(), &productsB); err != nil { t.Fatal(err) }
	if len(productsB) != 0 { t.Fatalf("tenant B saw tenant A products: %+v", productsB) }
	getProductB := authRequest(t, handler, "GET", "/products/"+itoa(product.ID), nil, tokenB)
	if getProductB.Code != http.StatusNotFound { t.Fatalf("cross-tenant product lookup status=%d", getProductB.Code) }

	for _, path := range []string{"/stock", "/stock/movements", "/sales", "/reports/sales-summary", "/reports/top-products", "/reports/low-stock", "/reports/branch-performance", "/reports/inventory-valuation"} {
		resp := authRequest(t, handler, "GET", path, nil, tokenB)
		if resp.Code != http.StatusOK { t.Fatalf("tenant B %s: %d %s", path, resp.Code, resp.Body.String()) }
		switch path {
		case "/stock":
			var rows []StockOut; if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil { t.Fatal(err) }; if len(rows) != 0 { t.Fatalf("tenant B saw tenant A stock: %+v", rows) }
		case "/stock/movements":
			var rows []Movement; if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil { t.Fatal(err) }; if len(rows) != 0 { t.Fatalf("tenant B saw tenant A movements: %+v", rows) }
		case "/sales":
			var rows []Sale; if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil { t.Fatal(err) }; if len(rows) != 0 { t.Fatalf("tenant B saw tenant A sales: %+v", rows) }
		case "/reports/sales-summary":
			var result SalesSummary; if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil { t.Fatal(err) }; if result.Totals.Orders != 0 || result.Totals.Revenue != 0 { t.Fatalf("tenant B sales summary leaked data: %+v", result) }
		case "/reports/top-products", "/reports/low-stock", "/reports/branch-performance":
			var rows []map[string]any; if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil { t.Fatal(err) }; if len(rows) != 0 { t.Fatalf("tenant B report %s leaked rows: %+v", path, rows) }
		case "/reports/inventory-valuation":
			var result Valuation; if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil { t.Fatal(err) }; if len(result.Branches) != 0 || result.Totals.Units != 0 { t.Fatalf("tenant B valuation leaked data: %+v", result) }
		}
	}
	getSaleB := authRequest(t, handler, "GET", "/sales/"+itoa(sale.ID), nil, tokenB)
	if getSaleB.Code != http.StatusNotFound { t.Fatalf("cross-tenant sale lookup status=%d", getSaleB.Code) }

	getB := authRequest(t, handler, "GET", "/branches/"+itoa(branch.ID), nil, tokenB)
	if getB.Code != http.StatusNotFound { t.Fatalf("cross-tenant branch lookup status=%d body=%s", getB.Code, getB.Body.String()) }

	legacy := httptest.NewRequest("GET", "/branches", nil)
	legacy.Header.Set("X-API-Key", "legacy-default-key-that-is-long-enough")
	legacyResp := httptest.NewRecorder()
	handler.ServeHTTP(legacyResp, legacy)
	if legacyResp.Code != http.StatusOK { t.Fatalf("legacy default tenant list status=%d", legacyResp.Code) }
	var legacyBranches []Branch
	if err := json.Unmarshal(legacyResp.Body.Bytes(), &legacyBranches); err != nil { t.Fatal(err) }
	if len(legacyBranches) != 0 { t.Fatalf("legacy default tenant saw another tenant's data: %+v", legacyBranches) }
}

func TestStaffRoleCannotChangeCatalogButCanReceiveStock(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "roles.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()
	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name":"Role Test","full_name":"Owner","email":"owner-role@example.test","password":"long-test-password-123",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"`; User authIdentity `json:"user"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }

	branchResp := authRequest(t, handler, "POST", "/branches", map[string]string{"code":"ROLE-B","name":"Role Branch"}, account.Token)
	if branchResp.Code != http.StatusCreated { t.Fatalf("create branch: %d %s", branchResp.Code, branchResp.Body.String()) }
	var branch Branch
	if err := json.Unmarshal(branchResp.Body.Bytes(), &branch); err != nil { t.Fatal(err) }
	productResp := authRequest(t, handler, "POST", "/products", map[string]any{"sku":"ROLE-P","name":"Role Product","unit_price":5}, account.Token)
	if productResp.Code != http.StatusCreated { t.Fatalf("create product: %d %s", productResp.Code, productResp.Body.String()) }
	var product Product
	if err := json.Unmarshal(productResp.Body.Bytes(), &product); err != nil { t.Fatal(err) }

	if _, err := db.Exec("UPDATE memberships SET role='staff' WHERE user_id=?", account.User.UserID); err != nil { t.Fatal(err) }
	denied := authRequest(t, handler, "POST", "/products", map[string]any{"sku":"BLOCKED","name":"Blocked","unit_price":1}, account.Token)
	if denied.Code != http.StatusForbidden { t.Fatalf("staff catalog write status=%d body=%s", denied.Code, denied.Body.String()) }
	allowed := authRequest(t, handler, "POST", "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":3}, account.Token)
	if allowed.Code != http.StatusCreated { t.Fatalf("staff stock receive status=%d body=%s", allowed.Code, allowed.Body.String()) }
	adjustDenied := authRequest(t, handler, "POST", "/stock/adjust", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity_change":-1,"note":"staff write-off"}, account.Token)
	if adjustDenied.Code != http.StatusForbidden { t.Fatalf("staff stock adjustment status=%d body=%s", adjustDenied.Code, adjustDenied.Body.String()) }
	transferDenied := authRequest(t, handler, "POST", "/stock/transfer", map[string]any{"from_branch_id":branch.ID,"to_branch_id":branch.ID+1,"product_id":product.ID,"quantity":1}, account.Token)
	if transferDenied.Code != http.StatusForbidden { t.Fatalf("staff stock transfer status=%d body=%s", transferDenied.Code, transferDenied.Body.String()) }
}


func TestProductionRejectsLegacyAPIKeyOwnerBypass(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "production-auth.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()

	s := newServer(db, "legacy-default-key-that-is-long-enough")
	s.production = true
	handler := s.routes()

	legacy := httptest.NewRequest("GET", "/branches", nil)
	legacy.Header.Set("X-API-Key", "legacy-default-key-that-is-long-enough")
	legacyResp := httptest.NewRecorder()
	handler.ServeHTTP(legacyResp, legacy)
	if legacyResp.Code != http.StatusUnauthorized {
		t.Fatalf("production accepted legacy API key: status=%d body=%s", legacyResp.Code, legacyResp.Body.String())
	}

	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "Production Test", "full_name": "Owner",
		"email": "production-owner@example.test", "password": "long-test-password-123",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }

	allowed := authRequest(t, handler, "POST", "/branches", map[string]string{"code":"PROD-1","name":"Main"}, account.Token)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("production bearer session was rejected: status=%d body=%s", allowed.Code, allowed.Body.String())
	}
}


func TestAuditEventsAreTenantScopedAndManagerRestricted(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) (string, authIdentity) {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": business + " Owner",
			"email": email, "password": "long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register: %d %s", resp.Code, resp.Body.String()) }
		var account struct { Token string `json:"token"`; User authIdentity `json:"user"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &account); err != nil { t.Fatal(err) }
		return account.Token, account.User
	}

	tokenA, userA := register("audit-a@example.test", "Audit A")
	tokenB, _ := register("audit-b@example.test", "Audit B")
	created := authRequest(t, handler, "POST", "/branches", map[string]string{
		"code": "AUDIT-A", "name": "Audit Branch",
	}, tokenA)
	if created.Code != http.StatusCreated { t.Fatalf("create branch: %d %s", created.Code, created.Body.String()) }

	events := authRequest(t, handler, "GET", "/audit", nil, tokenA)
	if events.Code != http.StatusOK { t.Fatalf("list audit: %d %s", events.Code, events.Body.String()) }
	var rows []auditEvent
	if err := json.Unmarshal(events.Body.Bytes(), &rows); err != nil { t.Fatal(err) }
	if len(rows) != 1 { t.Fatalf("expected one audit event, got %+v", rows) }
	if rows[0].ActorID == nil || *rows[0].ActorID != userA.UserID ||
		rows[0].Method != "POST" || rows[0].Status != http.StatusCreated {
		t.Fatalf("unexpected audit event: %+v", rows[0])
	}

	otherTenant := authRequest(t, handler, "GET", "/audit", nil, tokenB)
	if otherTenant.Code != http.StatusOK { t.Fatalf("other tenant audit: %d %s", otherTenant.Code, otherTenant.Body.String()) }
	var otherRows []auditEvent
	if err := json.Unmarshal(otherTenant.Body.Bytes(), &otherRows); err != nil { t.Fatal(err) }
	if len(otherRows) != 0 { t.Fatalf("audit events leaked across tenants: %+v", otherRows) }

	if _, err := db.Exec("UPDATE memberships SET role='staff' WHERE user_id=?", userA.UserID); err != nil { t.Fatal(err) }
	denied := authRequest(t, handler, "GET", "/audit", nil, tokenA)
	if denied.Code != http.StatusForbidden { t.Fatalf("staff audit access status=%d body=%s", denied.Code, denied.Body.String()) }
}


func TestOwnerManagesTeamAndSessionsStayInSelectedTenant(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "team-management.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) (string, authIdentity) {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": business + " User",
			"email": email, "password": "long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register %s: %d %s", email, resp.Code, resp.Body.String()) }
		var out struct { Token string `json:"token"`; User authIdentity `json:"user"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil { t.Fatal(err) }
		return out.Token, out.User
	}

	ownerToken, owner := register("team-owner@example.test", "Team Owner")
	_, other := register("team-user@example.test", "Personal Business")

	add := authRequest(t, handler, "POST", "/team/members", map[string]string{
		"email": "TEAM-USER@example.test", "role": "staff",
	}, ownerToken)
	if add.Code != http.StatusCreated { t.Fatalf("add member: %d %s", add.Code, add.Body.String()) }

	duplicate := authRequest(t, handler, "POST", "/team/members", map[string]string{
		"email": "team-user@example.test", "role": "staff",
	}, ownerToken)
	if duplicate.Code != http.StatusConflict { t.Fatalf("duplicate member status=%d body=%s", duplicate.Code, duplicate.Body.String()) }

	list := authRequest(t, handler, "GET", "/team/members", nil, ownerToken)
	if list.Code != http.StatusOK { t.Fatalf("list team: %d %s", list.Code, list.Body.String()) }
	var members []teamMember
	if err := json.Unmarshal(list.Body.Bytes(), &members); err != nil { t.Fatal(err) }
	if len(members) != 2 { t.Fatalf("expected owner and staff, got %+v", members) }

	// A user's login session must be scoped to the business they selected.
	login := authRequest(t, handler, "POST", "/auth/login", map[string]any{
		"email": "team-user@example.test", "password": "long-test-password-123",
		"tenant_id": owner.TenantID,
	}, "")
	if login.Code != http.StatusOK { t.Fatalf("tenant login: %d %s", login.Code, login.Body.String()) }
	var selected struct { Token string `json:"token"`; User authIdentity `json:"user"` }
	if err := json.Unmarshal(login.Body.Bytes(), &selected); err != nil { t.Fatal(err) }
	if selected.User.TenantID != owner.TenantID || selected.User.Role != "staff" {
		t.Fatalf("login selected wrong membership: %+v", selected.User)
	}

	// Staff cannot manage the team.
	for _, path := range []string{"/team/members"} {
		resp := authRequest(t, handler, "GET", path, nil, selected.Token)
		if resp.Code != http.StatusForbidden { t.Fatalf("staff team access %s status=%d", path, resp.Code) }
	}

	updated := authRequest(t, handler, "PATCH", "/team/members/"+itoa(other.UserID), map[string]string{"role":"manager"}, ownerToken)
	if updated.Code != http.StatusOK { t.Fatalf("update role: %d %s", updated.Code, updated.Body.String()) }
	me := authRequest(t, handler, "GET", "/auth/me", nil, selected.Token)
	if me.Code != http.StatusOK { t.Fatalf("selected session after role update: %d %s", me.Code, me.Body.String()) }
	var current authIdentity
	if err := json.Unmarshal(me.Body.Bytes(), &current); err != nil { t.Fatal(err) }
	if current.Role != "manager" { t.Fatalf("role not refreshed from membership: %+v", current) }

	ownerPromotion := authRequest(t, handler, "PATCH", "/team/members/"+itoa(other.UserID), map[string]string{"role":"owner"}, ownerToken)
	if ownerPromotion.Code != 422 { t.Fatalf("owner promotion status=%d", ownerPromotion.Code) }

	removed := authRequest(t, handler, "DELETE", "/team/members/"+itoa(other.UserID), nil, ownerToken)
	if removed.Code != http.StatusOK { t.Fatalf("remove member: %d %s", removed.Code, removed.Body.String()) }
	revoked := authRequest(t, handler, "GET", "/branches", nil, selected.Token)
	if revoked.Code != http.StatusUnauthorized { t.Fatalf("removed member's tenant session remained valid: %d", revoked.Code) }

	// Removing a membership from one business must not remove the user's own business.
	ownLogin := authRequest(t, handler, "POST", "/auth/login", map[string]any{
		"email":"team-user@example.test", "password":"long-test-password-123", "tenant_id":other.TenantID,
	}, "")
	if ownLogin.Code != http.StatusOK { t.Fatalf("user's own business login after removal: %d %s", ownLogin.Code, ownLogin.Body.String()) }
	if owner.UserID == other.UserID { t.Fatal("test users unexpectedly share an ID") }
}


func TestUserCanListAndSwitchBetweenBusinessMemberships(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "membership-switch.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) (string, authIdentity) {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": business + " User",
			"email": email, "password": "long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register: %d %s", resp.Code, resp.Body.String()) }
		var out struct { Token string `json:"token"`; User authIdentity `json:"user"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil { t.Fatal(err) }
		return out.Token, out.User
	}

	ownerToken, owner := register("switch-owner@example.test", "Switch Business")
	_, member := register("switch-member@example.test", "Personal Business")
	add := authRequest(t, handler, "POST", "/team/members", map[string]string{
		"email": "switch-member@example.test", "role": "staff",
	}, ownerToken)
	if add.Code != http.StatusCreated { t.Fatalf("add member: %d %s", add.Code, add.Body.String()) }

	memberships := authRequest(t, handler, "GET", "/auth/memberships", nil, ownerToken)
	if memberships.Code != http.StatusOK { t.Fatalf("list memberships: %d %s", memberships.Code, memberships.Body.String()) }
	var rows []map[string]any
	if err := json.Unmarshal(memberships.Body.Bytes(), &rows); err != nil { t.Fatal(err) }
	if len(rows) != 1 { t.Fatalf("owner should have one membership, got %+v", rows) }

	memberLogin := authRequest(t, handler, "POST", "/auth/login", map[string]any{
		"email": "switch-member@example.test", "password": "long-test-password-123",
		"tenant_id": member.TenantID,
	}, "")
	if memberLogin.Code != http.StatusOK { t.Fatalf("member login: %d %s", memberLogin.Code, memberLogin.Body.String()) }
	var loggedIn struct { Token string `json:"token"` }
	if err := json.Unmarshal(memberLogin.Body.Bytes(), &loggedIn); err != nil { t.Fatal(err) }

	switchResp := authRequest(t, handler, "POST", "/auth/switch", map[string]int64{"tenant_id": owner.TenantID}, loggedIn.Token)
	if switchResp.Code != http.StatusOK { t.Fatalf("switch membership: %d %s", switchResp.Code, switchResp.Body.String()) }
	var switched struct { Token string `json:"token"`; User authIdentity `json:"user"`; BusinessName string `json:"business_name"` }
	if err := json.Unmarshal(switchResp.Body.Bytes(), &switched); err != nil { t.Fatal(err) }
	if switched.User.TenantID != owner.TenantID || switched.User.Role != "staff" || switched.BusinessName != "Switch Business" {
		t.Fatalf("unexpected switched identity: %+v", switched)
	}
	me := authRequest(t, handler, "GET", "/auth/me", nil, switched.Token)
	if me.Code != http.StatusOK { t.Fatalf("switched session /me: %d %s", me.Code, me.Body.String()) }

	forbidden := authRequest(t, handler, "POST", "/auth/switch", map[string]int64{"tenant_id": member.TenantID + 999}, loggedIn.Token)
	if forbidden.Code != http.StatusForbidden { t.Fatalf("unauthorized tenant switch status=%d", forbidden.Code) }
}


func TestSessionManagementIsScopedToAuthenticatedUserAndTenant(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) string {
		t.Helper()
		resp := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": business + " Owner",
			"email": email, "password": "long-test-password-123",
		}, "")
		if resp.Code != http.StatusCreated { t.Fatalf("register: %d %s", resp.Code, resp.Body.String()) }
		var payload struct { Token string `json:"token"` }
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil { t.Fatal(err) }
		return payload.Token
	}
	tokenA := register("session-a@example.test", "Session A")
	tokenB := register("session-b@example.test", "Session B")

	// Login creates a second active session for the same user.
	login := authRequest(t, handler, "POST", "/auth/login", map[string]string{
		"email": "session-a@example.test", "password": "long-test-password-123",
	}, "")
	if login.Code != http.StatusOK { t.Fatalf("login: %d %s", login.Code, login.Body.String()) }
	var loginPayload struct { Token string `json:"token"` }
	if err := json.Unmarshal(login.Body.Bytes(), &loginPayload); err != nil { t.Fatal(err) }

	list := authRequest(t, handler, "GET", "/auth/sessions", nil, tokenA)
	if list.Code != http.StatusOK { t.Fatalf("list sessions: %d %s", list.Code, list.Body.String()) }
	var sessions []userSession
	if err := json.Unmarshal(list.Body.Bytes(), &sessions); err != nil { t.Fatal(err) }
	if len(sessions) != 2 { t.Fatalf("got %d sessions, want 2", len(sessions)) }
	currentCount := 0
	for _, session := range sessions { if session.Current { currentCount++ } }
	if currentCount != 1 { t.Fatalf("got %d current sessions, want exactly 1", currentCount) }

	// A different user cannot revoke the first user's session, even by ID.
	foreign := authRequest(t, handler, "DELETE", "/auth/sessions/"+itoa(sessions[0].ID), nil, tokenB)
	if foreign.Code != http.StatusNotFound { t.Fatalf("foreign revoke status=%d, want 404", foreign.Code) }

	revoke := authRequest(t, handler, "DELETE", "/auth/sessions/"+itoa(sessions[0].ID), nil, tokenA)
	if revoke.Code != http.StatusNoContent { t.Fatalf("revoke status=%d body=%s", revoke.Code, revoke.Body.String()) }

	after := authRequest(t, handler, "GET", "/auth/sessions", nil, tokenA)
	if after.Code != http.StatusOK { t.Fatalf("list after revoke: %d %s", after.Code, after.Body.String()) }
	sessions = nil
	if err := json.Unmarshal(after.Body.Bytes(), &sessions); err != nil { t.Fatal(err) }
	if len(sessions) != 1 { t.Fatalf("got %d sessions after revoke, want 1", len(sessions)) }
}
