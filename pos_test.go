package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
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


func TestConcurrentPOSCheckoutsCannotOversellStock(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-concurrent.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "Concurrent POS Store", "full_name": "Cashier One",
		"email": "concurrent-cashier@example.test", "password": "a-long-test-password",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }

	var branch Branch
	rec := authRequest(t, handler, "POST", "/branches", map[string]any{"code":"RACE-1","name":"Race Branch"}, account.Token)
	if rec.Code != http.StatusCreated { t.Fatalf("create branch: %d %s", rec.Code, rec.Body.String()) }
	if err := json.Unmarshal(rec.Body.Bytes(), &branch); err != nil { t.Fatal(err) }

	var product Product
	rec = authRequest(t, handler, "POST", "/products", map[string]any{"sku":"RACE-100","name":"Single Unit","unit_price":10.00,"cost_price":4.00}, account.Token)
	if rec.Code != http.StatusCreated { t.Fatalf("create product: %d %s", rec.Code, rec.Body.String()) }
	if err := json.Unmarshal(rec.Body.Bytes(), &product); err != nil { t.Fatal(err) }

	rec = authRequest(t, handler, "POST", "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":1}, account.Token)
	if rec.Code != http.StatusCreated { t.Fatalf("receive stock: %d %s", rec.Code, rec.Body.String()) }

	start := make(chan struct{})
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			body, _ := json.Marshal(map[string]any{
				"branch_id": branch.ID,
				"items": []any{map[string]any{"product_id":product.ID,"quantity":1}},
			})
			req := httptest.NewRequest(http.MethodPost, "/sales", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+account.Token)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			statuses <- response.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)

	created, conflicts := 0, 0
	for status := range statuses {
		switch status {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("unexpected concurrent checkout status: %d", status)
		}
	}
	if created != 1 || conflicts != 1 {
		t.Fatalf("expected exactly one successful checkout and one stock conflict; created=%d conflicts=%d", created, conflicts)
	}

	var stock []StockOut
	rec = authRequest(t, handler, "GET", "/stock?branch_id="+itoa(branch.ID), nil, account.Token)
	if rec.Code != http.StatusOK { t.Fatalf("read stock: %d %s", rec.Code, rec.Body.String()) }
	if err := json.Unmarshal(rec.Body.Bytes(), &stock); err != nil { t.Fatal(err) }
	if len(stock) != 1 || stock[0].Quantity != 0 {
		t.Fatalf("concurrent checkout oversold or corrupted stock: %+v", stock)
	}

	var sales []Sale
	rec = authRequest(t, handler, "GET", "/sales", nil, account.Token)
	if rec.Code != http.StatusOK { t.Fatalf("list sales: %d %s", rec.Code, rec.Body.String()) }
	if err := json.Unmarshal(rec.Body.Bytes(), &sales); err != nil { t.Fatal(err) }
	if len(sales) != 1 {
		t.Fatalf("expected one committed sale after concurrent checkout, got %d", len(sales))
	}
}


func TestConcurrentCashierShiftOpeningCreatesOnlyOneOpenShift(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-shift-race.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()
	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name": "Shift Race Store", "full_name": "Cashier Race",
		"email": "shift-race@example.test", "password": "a-long-test-password",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }
	var branch Branch
	rec := authRequest(t, handler, "POST", "/branches", map[string]any{"code":"SHIFT-RACE","name":"Shift Race"}, account.Token)
	if rec.Code != http.StatusCreated { t.Fatalf("branch: %d %s", rec.Code, rec.Body.String()) }
	if err := json.Unmarshal(rec.Body.Bytes(), &branch); err != nil { t.Fatal(err) }

	start := make(chan struct{})
	statuses := make(chan int, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(floatAmount float64) {
			defer wg.Done()
			<-start
			response := authRequest(t, handler, "POST", "/pos/shifts", map[string]any{
				"branch_id": branch.ID, "opening_float": floatAmount,
			}, account.Token)
			statuses <- response.Code
		}(float64(i))
	}
	close(start)
	wg.Wait()
	close(statuses)
	created, conflicts := 0, 0
	for status := range statuses {
		switch status {
		case http.StatusCreated: created++
		case http.StatusConflict: conflicts++
		default: t.Fatalf("unexpected shift-open status: %d", status)
		}
	}
	if created != 1 || conflicts != 1 {
		t.Fatalf("expected one open shift and one conflict; created=%d conflicts=%d", created, conflicts)
	}
	var openCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM cashier_shifts WHERE status = 'open'`).Scan(&openCount); err != nil { t.Fatal(err) }
	if openCount != 1 { t.Fatalf("expected exactly one open shift, got %d", openCount) }
}

func TestPOSShiftReportIncludesReconciliationAndIsTenantScoped(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "pos-report.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()

	register := func(email, business string) string {
		t.Helper()
		rec := authRequest(t, handler, "POST", "/auth/register", map[string]string{
			"business_name": business, "full_name": "Report Cashier",
			"email": email, "password": "a-long-test-password",
		}, "")
		if rec.Code != http.StatusCreated { t.Fatalf("register %s: %d %s", email, rec.Code, rec.Body.String()) }
		var account struct { Token string `json:"token"` }
		if err := json.Unmarshal(rec.Body.Bytes(), &account); err != nil { t.Fatal(err) }
		return account.Token
	}
	ownerToken := register("report-owner@example.test", "Report Store")
	request := func(token, method, path string, body any, want int, out any) {
		t.Helper()
		rec := authRequest(t, handler, method, path, body, token)
		if rec.Code != want { t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, want, rec.Body.String()) }
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil { t.Fatalf("decode %s: %v", path, err) }
		}
	}

	var branch Branch
	request(ownerToken, "POST", "/branches", map[string]any{"code":"REPORT-1","name":"Report Branch"}, http.StatusCreated, &branch)
	var product Product
	request(ownerToken, "POST", "/products", map[string]any{"sku":"REPORT-1","name":"Report Item","unit_price":25,"cost_price":10}, http.StatusCreated, &product)
	request(ownerToken, "POST", "/stock/receive", map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":4}, http.StatusCreated, nil)
	var shift CashierShift
	request(ownerToken, "POST", "/pos/shifts", map[string]any{"branch_id":branch.ID,"opening_float":500}, http.StatusCreated, &shift)
	request(ownerToken, "POST", "/sales", map[string]any{
		"branch_id": branch.ID, "shift_id": shift.ID,
		"items": []any{map[string]any{"product_id":product.ID,"quantity":2}},
		"payments": []any{map[string]any{"method":"cash","amount":50}},
	}, http.StatusCreated, nil)
	var closed CashierShift
	request(ownerToken, "POST", "/pos/shifts/"+itoa(shift.ID)+"/close", map[string]any{"closing_count":550}, http.StatusOK, &closed)

	var report struct {
		Shift CashierShift `json:"shift"`
		Sales []Sale `json:"sales"`
		TransactionCount int `json:"transaction_count"`
	}
	request(ownerToken, "GET", "/pos/shifts/"+itoa(shift.ID)+"/report", nil, http.StatusOK, &report)
	if report.Shift.ID != shift.ID || report.Shift.Status != "closed" { t.Fatalf("report did not return the closed shift: %+v", report.Shift) }
	if report.Shift.ExpectedCash != 550 || report.Shift.Difference == nil || *report.Shift.Difference != 0 {
		t.Fatalf("report reconciliation totals are incorrect: %+v", report.Shift)
	}
	if report.TransactionCount != 1 || len(report.Sales) != 1 || report.Sales[0].Total != 50 {
		t.Fatalf("report should contain the completed sale: %+v", report)
	}

	otherToken := register("other-report-owner@example.test", "Other Store")
	request(otherToken, "GET", "/pos/shifts/"+itoa(shift.ID)+"/report", nil, http.StatusNotFound, nil)
}

