package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestPOSCatalogSnapshotIsTenantScopedAndReadOnly(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-integration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) string {
		t.Helper()
		rec := authRequest(t, handler, http.MethodPost, "/auth/register", map[string]string{
			"business_name": business, "full_name": "POS User",
			"email": email, "password": "a-long-test-password",
		}, "")
		if rec.Code != http.StatusCreated {
			t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
		}
		var out struct { Token string `json:"token"` }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Token
	}
	owner := register("pos-owner@example.test", "POS Owner")
	other := register("pos-other@example.test", "Other Business")

	branchRec := authRequest(t, handler, http.MethodPost, "/branches", map[string]any{
		"code": "POS-1", "name": "POS Branch",
	}, owner)
	if branchRec.Code != http.StatusCreated {
		t.Fatalf("create branch: %d %s", branchRec.Code, branchRec.Body.String())
	}
	var branch Branch
	if err := json.Unmarshal(branchRec.Body.Bytes(), &branch); err != nil {
		t.Fatal(err)
	}

	productRec := authRequest(t, handler, http.MethodPost, "/products", map[string]any{
		"sku": "POS-100", "name": "POS Product", "unit_price": 12.50, "cost_price": 7.00,
	}, owner)
	if productRec.Code != http.StatusCreated {
		t.Fatalf("create product: %d %s", productRec.Code, productRec.Body.String())
	}
	var product Product
	if err := json.Unmarshal(productRec.Body.Bytes(), &product); err != nil {
		t.Fatal(err)
	}
	receive := authRequest(t, handler, http.MethodPost, "/stock/receive", map[string]any{
		"branch_id": branch.ID, "product_id": product.ID, "quantity": 9,
	}, owner)
	if receive.Code != http.StatusCreated {
		t.Fatalf("receive stock: %d %s", receive.Code, receive.Body.String())
	}

	path := "/integrations/pos/catalog?branch_id=" + itoa(branch.ID)
	rec := authRequest(t, handler, http.MethodGet, path, nil, owner)
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog snapshot: %d %s", rec.Code, rec.Body.String())
	}
	var snapshot POSCatalogSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Branch == nil || snapshot.Branch.ID != branch.ID {
		t.Fatalf("wrong branch in snapshot: %+v", snapshot.Branch)
	}
	if len(snapshot.Products) != 1 || snapshot.Products[0].ID != product.ID {
		t.Fatalf("wrong products in snapshot: %+v", snapshot.Products)
	}
	if len(snapshot.Stock) != 1 || snapshot.Stock[0].ProductID != product.ID || snapshot.Stock[0].Quantity != 9 {
		t.Fatalf("wrong stock in snapshot: %+v", snapshot.Stock)
	}

	// The endpoint is read-only: loading a snapshot must not change stock.
	stockRec := authRequest(t, handler, http.MethodGet, "/stock?branch_id="+itoa(branch.ID), nil, owner)
	var stock []StockOut
	if stockRec.Code != http.StatusOK { t.Fatalf("read stock: %d %s", stockRec.Code, stockRec.Body.String()) }
	if err := json.Unmarshal(stockRec.Body.Bytes(), &stock); err != nil { t.Fatal(err) }
	if len(stock) != 1 || stock[0].Quantity != 9 {
		t.Fatalf("catalog read changed stock: %+v", stock)
	}

	// A valid session from another tenant cannot use the first tenant's branch ID.
	crossTenant := authRequest(t, handler, http.MethodGet, path, nil, other)
	if crossTenant.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant branch access status=%d body=%s", crossTenant.Code, crossTenant.Body.String())
	}
	unauthenticated := authRequest(t, handler, http.MethodGet, path, nil, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated access status=%d", unauthenticated.Code)
	}
	missingBranch := authRequest(t, handler, http.MethodGet, "/integrations/pos/catalog", nil, owner)
	if missingBranch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing branch status=%d body=%s", missingBranch.Code, missingBranch.Body.String())
	}
}
