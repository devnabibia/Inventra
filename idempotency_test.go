package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"math"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestSaleIdempotencyPreventsDuplicateOfflineRetries(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "idempotency.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	handler := newServer(db, "").routes()
	reg := authRequest(t, handler, "POST", "/auth/register", map[string]string{
		"business_name":"Idempotency Store","full_name":"Cashier",
		"email":"idempotency@example.test","password":"long-test-password",
	}, "")
	if reg.Code != http.StatusCreated { t.Fatalf("register: %d %s", reg.Code, reg.Body.String()) }
	var account struct { Token string `json:"token"` }
	if err := json.Unmarshal(reg.Body.Bytes(), &account); err != nil { t.Fatal(err) }

	call := func(method,path string, body any, key string) *httptest.ResponseRecorder {
		raw,_:=json.Marshal(body)
		req:=httptest.NewRequest(method,path,bytes.NewReader(raw))
		req.Header.Set("Authorization","Bearer "+account.Token)
		req.Header.Set("Content-Type","application/json")
		if key!="" { req.Header.Set("Idempotency-Key",key) }
		rec:=httptest.NewRecorder(); handler.ServeHTTP(rec,req); return rec
	}
	branchResp:=call("POST","/branches",map[string]any{"code":"MAIN","name":"Main"},"")
	if branchResp.Code!=http.StatusCreated { t.Fatalf("branch: %d %s",branchResp.Code,branchResp.Body.String()) }
	var branch Branch; _=json.Unmarshal(branchResp.Body.Bytes(),&branch)
	productResp:=call("POST","/products",map[string]any{"sku":"SKU-1","name":"Product","unit_price":10},"")
	if productResp.Code!=http.StatusCreated { t.Fatalf("product: %d %s",productResp.Code,productResp.Body.String()) }
	var product Product; _=json.Unmarshal(productResp.Body.Bytes(),&product)
	stockResp:=call("POST","/stock/receive",map[string]any{"branch_id":branch.ID,"product_id":product.ID,"quantity":5},"")
	if stockResp.Code!=http.StatusCreated { t.Fatalf("stock: %d %s",stockResp.Code,stockResp.Body.String()) }

	payload:=map[string]any{"branch_id":branch.ID,"items":[]any{map[string]any{"product_id":product.ID,"quantity":2}}}
	first:=call("POST","/sales",payload,"offline-checkout-1")
	if first.Code!=http.StatusCreated { t.Fatalf("first checkout: %d %s",first.Code,first.Body.String()) }
	var firstSale Sale; _=json.Unmarshal(first.Body.Bytes(),&firstSale)
	second:=call("POST","/sales",payload,"offline-checkout-1")
	if second.Code!=http.StatusOK { t.Fatalf("retry: %d %s",second.Code,second.Body.String()) }
	var secondSale Sale; _=json.Unmarshal(second.Body.Bytes(),&secondSale)
	if firstSale.ID!=secondSale.ID { t.Fatalf("retry created a second sale: first=%d second=%d",firstSale.ID,secondSale.ID) }

	// A key is bound to its original request. Reusing it for a different
	// basket must fail rather than silently returning the earlier receipt.
	changedPayload:=map[string]any{"branch_id":branch.ID,"items":[]any{map[string]any{"product_id":product.ID,"quantity":1}}}
	mismatch:=call("POST","/sales",changedPayload,"offline-checkout-1")
	if mismatch.Code!=http.StatusConflict { t.Fatalf("reused key with changed basket: %d %s",mismatch.Code,mismatch.Body.String()) }
	var tenantID int64
	if err:=db.QueryRow("SELECT tenant_id FROM branches WHERE id=?",branch.ID).Scan(&tenantID); err!=nil { t.Fatal(err) }
	var remaining int64
	if err:=db.QueryRow("SELECT quantity FROM stock WHERE tenant_id=? AND branch_id=? AND product_id=?",tenantID,branch.ID,product.ID).Scan(&remaining); err!=nil { t.Fatal(err) }
	if remaining!=3 { t.Fatalf("stock after retry=%d, want 3",remaining) }

	// Duplicate lines are merged before checkout; their sum must not wrap
	// around int64 and turn an impossible basket into a small quantity.
	var salesBefore int
	if err:=db.QueryRow("SELECT COUNT(*) FROM sales WHERE tenant_id=?",tenantID).Scan(&salesBefore); err!=nil { t.Fatal(err) }
	overflowPayload:=map[string]any{
		"branch_id":branch.ID,
		"items":[]any{
			map[string]any{"product_id":product.ID,"quantity":int64(math.MaxInt64)},
			map[string]any{"product_id":product.ID,"quantity":int64(1)},
		},
	}
	overflow:=call("POST","/sales",overflowPayload,"")
	if overflow.Code!=http.StatusUnprocessableEntity { t.Fatalf("overflow checkout: %d %s",overflow.Code,overflow.Body.String()) }
	var salesAfter int
	if err:=db.QueryRow("SELECT COUNT(*) FROM sales WHERE tenant_id=?",tenantID).Scan(&salesAfter); err!=nil { t.Fatal(err) }
	if salesAfter!=salesBefore { t.Fatalf("overflow checkout created a sale: before=%d after=%d",salesBefore,salesAfter) }
}
