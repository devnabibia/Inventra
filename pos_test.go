package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestPOSShiftAndSplitPaymentFlow(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "POS Test Store", "full_name": "Cashier One",
		"email": "cashier@example.test", "password": "a-long-test-password",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"`; User authIdentity `json:"user"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }
	if account.Token == "" || account.User.UserID == 0 { t.Fatal("registration did not return a cashier session") }

	do := func(method, path string, body any, want int, out any) {
		t.Helper()
		rec := authRequest(t, handler, method, path, body, account.Token)
		if rec.Code != want { t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, want, rec.Body.String()) }
		if out != nil { if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil { t.Fatalf("decode %s: %v", path, err) } }
	}

	var branch Branch
	do("POST", "/branches", map[string]any{"code":"POS-1","name":"POS Branch"}, http.StatusCreated, &branch)
	var product Product
	do("POST", "/products", map[string]any{"sku":"POS-100","name":"POS Product","unit_price":10.10,"cost_price":5.00}, http.StatusCreated, &product)
	do("POST", "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":10}, http.StatusCreated, nil)

	var shift CashierShift
	do("POST", "/pos/shifts", map[string]any{"branch_id":branch.ID,"opening_float":2000}, http.StatusCreated, &shift)
	if shift.Status != "open" || shift.UserID != account.User.UserID { t.Fatalf("unexpected shift: %+v", shift) }
	do("POST", "/pos/shifts", map[string]any{"branch_id":branch.ID,"opening_float":0}, http.StatusConflict, nil)

	var sale Sale
	do("POST", "/sales", map[string]any{
		"branch_id":branch.ID, "shift_id":shift.ID,
		"items":[]any{map[string]any{"product_id":product.ID,"quantity":2}},
		"payments":[]any{
			map[string]any{"method":"cash","amount":5.20},
			map[string]any{"method":"mpesa","amount":15.00,"reference":"QWE123"},
		},
	}, http.StatusCreated, &sale)
	if sale.Total != 20.20 || len(sale.Payments) != 2 { t.Fatalf("split payment not persisted: %+v", sale) }
	if sale.Payments[0].Method != "cash" || sale.Payments[1].Method != "mpesa" { t.Fatalf("unexpected payment methods: %+v", sale.Payments) }

	var stockRows []StockOut
	do("GET", "/stock?branch_id="+itoa(branch.ID), nil, http.StatusOK, &stockRows)
	if len(stockRows) != 1 || stockRows[0].Quantity != 8 { t.Fatalf("stock not deducted after POS checkout: %+v", stockRows) }

	do("POST", "/sales", map[string]any{
		"branch_id":branch.ID,
		"items":[]any{map[string]any{"product_id":product.ID,"quantity":1}},
		"payments":[]any{map[string]any{"method":"card","amount":1.00}},
	}, http.StatusUnprocessableEntity, nil)
	// A failed payment validation must roll back the sale and stock movement.
	var afterBadPayment []StockOut
	do("GET", "/stock?branch_id="+itoa(branch.ID), nil, http.StatusOK, &afterBadPayment)
	if len(afterBadPayment) != 1 || afterBadPayment[0].Quantity != 8 { t.Fatalf("stock changed after rejected payment: %+v", afterBadPayment) }
	var otherBranch Branch
	do("POST", "/branches", map[string]any{"code":"POS-2","name":"Other POS Branch"}, http.StatusCreated, &otherBranch)
	// A cashier shift cannot be reused to sell from a different branch.
	do("POST", "/sales", map[string]any{
		"branch_id":otherBranch.ID, "shift_id":shift.ID,
		"items":[]any{map[string]any{"product_id":product.ID,"quantity":1}},
		"payments":[]any{map[string]any{"method":"cash","amount":10.10}},
	}, http.StatusConflict, nil)
	var closed CashierShift
	do("POST", "/pos/shifts/"+itoa(shift.ID)+"/close", map[string]any{"closing_count":2010.50}, http.StatusOK, &closed)
	if closed.ExpectedCash != 2005.20 || closed.Difference == nil || *closed.Difference < 5.29 || *closed.Difference > 5.31 { t.Fatalf("cash reconciliation wrong: %+v", closed) }
	// A closed shift must not accept another checkout.
	do("POST", "/sales", map[string]any{
		"branch_id":branch.ID, "shift_id":shift.ID,
		"items":[]any{map[string]any{"product_id":product.ID,"quantity":1}},
		"payments":[]any{map[string]any{"method":"cash","amount":10.10}},
	}, http.StatusConflict, nil)
	var currentStock []StockOut
	do("GET", "/stock?branch_id="+itoa(branch.ID), nil, http.StatusOK, &currentStock)
	if len(currentStock) != 1 || currentStock[0].Quantity != 8 { t.Fatalf("stock changed after rejected closed-shift checkout: %+v", currentStock) }
	var current map[string]any
	do("GET", "/pos/shifts/current", nil, http.StatusOK, &current)
	if current["shift"] != nil { t.Fatalf("closed shift is still current: %+v", current) }
}

func TestPOSShiftRequiresBearerIdentity(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-auth.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	rec := authRequest(t, newServer(db, "").routes(), "POST", "/pos/shifts", map[string]any{"branch_id":1,"opening_float":0}, "")
	if rec.Code != http.StatusUnauthorized { t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String()) }
}
