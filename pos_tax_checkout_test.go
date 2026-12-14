package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestTenantTaxPolicyAppliesToPOSCheckoutAndIsIdempotent(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-tax.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()
	reg := authRequest(t, handler, http.MethodPost, "/auth/register", map[string]string{
		"business_name":"Tax Store", "full_name":"Owner",
		"email":"tax-owner@example.test", "password":"a-long-test-password",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }

	do := func(method, path string, body any, want int, out any) {
		t.Helper()
		rec := authRequest(t, handler, method, path, body, account.Token)
		if rec.Code != want { t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, want, rec.Body.String()) }
		if out != nil { if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil { t.Fatal(err) } }
	}
	do(http.MethodPatch, "/settings/tax", map[string]any{"tax_rate_bps":1600}, http.StatusOK, nil)
	var settings taxSettingsResponse
	do(http.MethodGet, "/settings/tax", nil, http.StatusOK, &settings)
	if settings.TaxRateBps != 1600 { t.Fatalf("tax policy not persisted: %+v", settings) }

	var branch Branch
	do(http.MethodPost, "/branches", map[string]any{"code":"TAX-1","name":"Tax Branch"}, http.StatusCreated, &branch)
	var product Product
	do(http.MethodPost, "/products", map[string]any{"sku":"TAX-1","name":"Tax Item","unit_price":10.10,"cost_price":5}, http.StatusCreated, &product)
	do(http.MethodPost, "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":4}, http.StatusCreated, nil)

	body := map[string]any{
		"branch_id":branch.ID,
		"items":[]any{map[string]any{"product_id":product.ID,"quantity":2}},
		"discount_cents":200,
		"payments":[]any{map[string]any{"method":"cash","amount":21.11}},
	}
	reqBody, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/sales", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+account.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "pos-tax-checkout-001")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusCreated { t.Fatalf("checkout: %d %s", response.Code, response.Body.String()) }
	var sale Sale
	if err := json.Unmarshal(response.Body.Bytes(), &sale); err != nil { t.Fatal(err) }
	if sale.Subtotal != 20.20 || sale.Discount != 2 || sale.Tax != 2.91 || sale.Total != 21.11 {
		t.Fatalf("incorrect server-calculated sale amounts: %+v", sale)
	}

	retry := httptest.NewRequest(http.MethodPost, "/sales", bytes.NewReader(reqBody))
	retry.Header.Set("Authorization", "Bearer "+account.Token)
	retry.Header.Set("Content-Type", "application/json")
	retry.Header.Set("Idempotency-Key", "pos-tax-checkout-001")
	retryResponse := httptest.NewRecorder()
	handler.ServeHTTP(retryResponse, retry)
	if retryResponse.Code != http.StatusOK { t.Fatalf("idempotent retry: %d %s", retryResponse.Code, retryResponse.Body.String()) }
	var retried Sale
	if err := json.Unmarshal(retryResponse.Body.Bytes(), &retried); err != nil { t.Fatal(err) }
	if retried.ID != sale.ID { t.Fatalf("retry created a second sale: original=%d retry=%d", sale.ID, retried.ID) }

    reconciled := authRequest(t, handler, http.MethodGet, "/sales/by-idempotency/pos-tax-checkout-001", nil, account.Token)
    if reconciled.Code != http.StatusOK { t.Fatalf("idempotency reconciliation: %d %s", reconciled.Code, reconciled.Body.String()) }
    var reconciledSale Sale
    if err := json.Unmarshal(reconciled.Body.Bytes(), &reconciledSale); err != nil { t.Fatal(err) }
    if reconciledSale.ID != sale.ID { t.Fatalf("reconciliation returned sale %d, want %d", reconciledSale.ID, sale.ID) }

	body["discount_cents"] = 300
	changedBody, _ := json.Marshal(body)
	conflict := httptest.NewRequest(http.MethodPost, "/sales", bytes.NewReader(changedBody))
	conflict.Header.Set("Authorization", "Bearer "+account.Token)
	conflict.Header.Set("Content-Type", "application/json")
	conflict.Header.Set("Idempotency-Key", "pos-tax-checkout-001")
	conflictResponse := httptest.NewRecorder()
	handler.ServeHTTP(conflictResponse, conflict)
	if conflictResponse.Code != http.StatusConflict { t.Fatalf("changed-body retry should conflict, got %d: %s", conflictResponse.Code, conflictResponse.Body.String()) }
}
