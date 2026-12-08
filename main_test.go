package main

import (
	"time"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
)

type client struct {
	t    *testing.T
	base string
	key  string
}

func newTestClient(t *testing.T, key string) *client {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newServer(db, key).routes())
	t.Cleanup(func() { srv.Close(); db.Close() })
	return &client{t: t, base: srv.URL, key: key}
}

// do sends a request, decodes a 2xx JSON body into out, and returns the status code.
func (c *client) do(method, path string, body, out any) int {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("X-API-Key", c.key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Errorf("%s %s: %v", method, path, err)
		return -1
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Errorf("decode %s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func (c *client) expect(want int, method, path string, body, out any) {
	c.t.Helper()
	if got := c.do(method, path, body, out); got != want {
		c.t.Fatalf("%s %s: got status %d, want %d", method, path, got, want)
	}
}

type m = map[string]any

func TestFullFlow(t *testing.T) {
	c := newTestClient(t, "")
	var nbo, ksm Branch
	var prod, duplicateSKUProduct Product
	c.expect(201, "POST", "/branches", m{"code": "NBO", "name": "Nairobi"}, &nbo)
	c.expect(201, "POST", "/branches", m{"code": "KSM", "name": "Kisumu"}, &ksm)
	c.expect(409, "POST", "/branches", m{"code": "NBO", "name": "Dup"}, nil)
	c.expect(422, "POST", "/branches", m{"code": "", "name": "x"}, nil)
	c.expect(400, "POST", "/branches", m{"code": "Z", "name": "x", "bogus": 1}, nil)
	c.expect(404, "GET", "/branches/999", nil, nil)

	c.expect(201, "POST", "/products", m{"sku": "A1", "name": "Widget", "unit_price": 10.10,
		"cost_price": 6.05, "reorder_level": 5}, &prod)
	c.expect(409, "POST", "/products", m{"sku": "A1", "name": "Widget", "unit_price": 1}, nil)
	c.expect(201, "POST", "/products", m{"sku": "A1", "name": "Different Widget", "unit_price": 1}, &duplicateSKUProduct)
	var barcoded Product
	c.expect(201, "POST", "/products", m{"sku": "EAN-001", "barcode": "6001234567890", "name": "Barcode Widget", "unit_price": 25}, &barcoded)
	if barcoded.Barcode == nil || *barcoded.Barcode != "6001234567890" { t.Fatalf("barcode not returned: %+v", barcoded) }
	c.expect(409, "POST", "/products", m{"sku": "EAN-002", "barcode": "6001234567890", "name": "Duplicate Barcode", "unit_price": 10}, nil)
	c.expect(200, "PATCH", "/products/"+itoa(barcoded.ID), m{"barcode": "6001234567891"}, &barcoded)
	if barcoded.Barcode == nil || *barcoded.Barcode != "6001234567891" { t.Fatalf("barcode update failed: %+v", barcoded) }
	c.expect(200, "PATCH", "/products/"+itoa(barcoded.ID), m{"barcode": ""}, &barcoded)
	if barcoded.Barcode != nil { t.Fatalf("barcode clear failed: %+v", barcoded) }
	c.expect(204, "DELETE", "/products/"+itoa(barcoded.ID), nil, nil)
	if prod.UnitPrice != 10.10 || prod.CostPrice != 6.05 {
		t.Fatalf("price round-trip wrong: %+v", prod)
	}

	stockQty := func(branch int64) int64 {
		var st []StockOut
		c.expect(200, "GET", "/stock?branch_id="+itoa(branch), nil, &st)
		if len(st) == 0 {
			return 0
		}
		return st[0].Quantity
	}

	c.expect(201, "POST", "/stock/receive", m{"branch_id": nbo.ID, "product_id": prod.ID, "quantity": 20}, nil)

	// Overselling is rejected and nothing is persisted.
	c.expect(409, "POST", "/sales", m{"branch_id": nbo.ID, "items": []m{{"product_id": prod.ID, "quantity": 21}}}, nil)
	var sales []Sale
	c.expect(200, "GET", "/sales", nil, &sales)
	if len(sales) != 0 {
		t.Fatalf("failed sale was persisted: %+v", sales)
	}

	// Duplicate lines merge; totals use cents.
	var sale Sale
	c.expect(201, "POST", "/sales", m{"branch_id": nbo.ID, "items": []m{
		{"product_id": prod.ID, "quantity": 4}, {"product_id": prod.ID, "quantity": 1}}}, &sale)
	if sale.Total != 50.50 || len(sale.Items) != 1 || sale.Items[0].Quantity != 5 {
		t.Fatalf("unexpected sale: %+v", sale)
	}
	if q := stockQty(nbo.ID); q != 15 {
		t.Fatalf("stock after sale = %d, want 15", q)
	}

	// Transfer 12 to Kisumu -> Nairobi has 3 left (<= reorder level 5).
	var moves []Movement
	c.expect(201, "POST", "/stock/transfer", m{"from_branch_id": nbo.ID, "to_branch_id": ksm.ID,
		"product_id": prod.ID, "quantity": 12}, &moves)
	if len(moves) != 2 {
		t.Fatalf("transfer should return 2 movements, got %d", len(moves))
	}
	c.expect(422, "POST", "/stock/transfer", m{"from_branch_id": nbo.ID, "to_branch_id": nbo.ID,
		"product_id": prod.ID, "quantity": 1}, nil)
	c.expect(409, "POST", "/stock/transfer", m{"from_branch_id": nbo.ID, "to_branch_id": ksm.ID,
		"product_id": prod.ID, "quantity": 99}, nil)
	var low []LowStockRow
	c.expect(200, "GET", "/reports/low-stock", nil, &low)
	if len(low) != 1 || low[0].Branch != "Nairobi" || low[0].SuggestedReorder != 7 {
		t.Fatalf("low stock report wrong: %+v", low)
	}

	// Void returns items; second void conflicts.
	c.expect(200, "POST", "/sales/"+itoa(sale.ID)+"/void", nil, &sale)
	if sale.Status != "voided" {
		t.Fatalf("status = %s", sale.Status)
	}
	c.expect(409, "POST", "/sales/"+itoa(sale.ID)+"/void", nil, nil)
	if q := stockQty(nbo.ID); q != 8 {
		t.Fatalf("stock after void = %d, want 8", q)
	}

	// Adjustment (damaged goods) and the ledger.
	c.expect(201, "POST", "/stock/adjust", m{"branch_id": nbo.ID, "product_id": prod.ID,
		"quantity_change": -2, "note": "damaged"}, nil)
	c.expect(409, "POST", "/stock/adjust", m{"branch_id": nbo.ID, "product_id": prod.ID,
		"quantity_change": -100, "note": "oops"}, nil)
	c.expect(200, "GET", "/stock/movements?branch_id="+itoa(nbo.ID)+"&type=adjust", nil, &moves)
	if len(moves) != 1 || moves[0].QuantityChange != -2 {
		t.Fatalf("movements wrong: %+v", moves)
	}

	// Reports: only the Kisumu sale (3 x 10.10) counts; the voided sale is excluded.
	c.expect(201, "POST", "/sales", m{"branch_id": ksm.ID, "customer": "Amina",
		"items": []m{{"product_id": prod.ID, "quantity": 3}}}, nil)
	var sum SalesSummary
	c.expect(200, "GET", "/reports/sales-summary?group_by=month", nil, &sum)
	if sum.Totals.Revenue != 30.30 || sum.Totals.Profit != 12.15 || sum.Totals.Orders != 1 || sum.Totals.AvgOrderValue != 30.30 {
		t.Fatalf("summary wrong: %+v", sum)
	}
	var top []TopProduct
	c.expect(200, "GET", "/reports/top-products?by=units", nil, &top)
	if len(top) != 1 || top[0].UnitsSold != 3 {
		t.Fatalf("top products wrong: %+v", top)
	}
	var perf []BranchPerformance
	c.expect(200, "GET", "/reports/branch-performance", nil, &perf)
	if len(perf) != 2 || perf[0].Code != "KSM" || perf[1].Revenue != 0 {
		t.Fatalf("branch performance wrong: %+v", perf)
	}
	var val Valuation
	c.expect(200, "GET", "/reports/inventory-valuation", nil, &val)
	if val.Totals.Units != 6+9 || val.Totals.CostValue != 15*6.05 {
		t.Fatalf("valuation wrong: %+v", val)
	}

	// Soft delete both products; neither should appear in the default listing.
	c.expect(204, "DELETE", "/products/"+itoa(prod.ID), nil, nil)
	c.expect(204, "DELETE", "/products/"+itoa(duplicateSKUProduct.ID), nil, nil)
	var plist []Product
	c.expect(200, "GET", "/products", nil, &plist)
	if len(plist) != 0 {
		t.Fatalf("inactive product listed: %+v", plist)
	}
	c.expect(409, "POST", "/sales", m{"branch_id": nbo.ID, "items": []m{{"product_id": prod.ID, "quantity": 1}}}, nil)
}

// 25 concurrent buyers compete for 10 units: exactly 10 must succeed.
func TestConcurrentSalesNeverOversell(t *testing.T) {
	c := newTestClient(t, "")
	var b Branch
	var p Product
	c.expect(201, "POST", "/branches", m{"code": "B1", "name": "Main"}, &b)
	c.expect(201, "POST", "/products", m{"sku": "X", "name": "X", "unit_price": 1}, &p)
	c.expect(201, "POST", "/stock/receive", m{"branch_id": b.ID, "product_id": p.ID, "quantity": 10}, nil)

	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, conflict := 0, 0
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code := c.do("POST", "/sales", m{"branch_id": b.ID, "items": []m{{"product_id": p.ID, "quantity": 1}}}, nil)
			mu.Lock()
			defer mu.Unlock()
			switch code {
			case 201:
				ok++
			case 409:
				conflict++
			}
		}()
	}
	wg.Wait()
	if ok != 10 || conflict != 15 {
		t.Fatalf("ok=%d conflict=%d, want 10/15", ok, conflict)
	}
	var st []StockOut
	c.expect(200, "GET", "/stock", nil, &st)
	if st[0].Quantity != 0 {
		t.Fatalf("final stock = %d, want 0", st[0].Quantity)
	}
}

func TestAPIKey(t *testing.T) {
	c := newTestClient(t, "secret")
	good := c.key
	c.key = ""
	c.expect(401, "GET", "/branches", nil, nil)
	c.expect(200, "GET", "/health", nil, nil) // health stays open for load balancers
	c.key = "wrong"
	c.expect(401, "GET", "/branches", nil, nil)
	c.key = good
	c.expect(200, "GET", "/branches", nil, nil)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}


func TestProductionRequiresStrongAPIKey(t *testing.T) {
	if err := validateRuntimeConfig("production", ""); err == nil {
		t.Fatal("production accepted an empty API key")
	}
	if err := validateRuntimeConfig("production", "short"); err == nil {
		t.Fatal("production accepted a short API key")
	}
	if err := validateRuntimeConfig("production", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("valid production key rejected: %v", err)
	}
	if err := validateRuntimeConfig("development", ""); err != nil {
		t.Fatalf("development should allow no API key: %v", err)
	}
}

func TestHealthIncludesDatabaseReadinessAndSecurityHeaders(t *testing.T) {
	c := newTestClient(t, "")
	resp, err := http.Get(c.base + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers: %#v", resp.Header)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["database"] != "ok" {
		t.Fatalf("unexpected health response: %#v", body)
	}
}

func TestCORSAllowlistAndPreflight(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "cors.db"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	s := newServer(db, "")
	s.corsOrigins = []string{"https://dashboard.example.test"}
	handler := s.routes()

	allowed := httptest.NewRequest("GET", "/health", nil)
	allowed.Header.Set("Origin", "https://dashboard.example.test")
	allowedResp := httptest.NewRecorder()
	handler.ServeHTTP(allowedResp, allowed)
	if allowedResp.Code != http.StatusOK || allowedResp.Header().Get("Access-Control-Allow-Origin") != "https://dashboard.example.test" {
		t.Fatalf("allowed CORS origin: status=%d headers=%v", allowedResp.Code, allowedResp.Header())
	}

	blocked := httptest.NewRequest("GET", "/health", nil)
	blocked.Header.Set("Origin", "https://attacker.example.test")
	blockedResp := httptest.NewRecorder()
	handler.ServeHTTP(blockedResp, blocked)
	if blockedResp.Code != http.StatusForbidden { t.Fatalf("untrusted origin status=%d", blockedResp.Code) }

	preflight := httptest.NewRequest("OPTIONS", "/products", nil)
	preflight.Header.Set("Origin", "https://dashboard.example.test")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	preflightResp := httptest.NewRecorder()
	handler.ServeHTTP(preflightResp, preflight)
	if preflightResp.Code != http.StatusNoContent || preflightResp.Header().Get("Access-Control-Allow-Headers") == "" {
		t.Fatalf("preflight status=%d headers=%v", preflightResp.Code, preflightResp.Header())
	}
}

func TestProductionRequiresPostgresURL(t *testing.T) {
	if err := validateProductionDatabase("production", ""); err == nil {
		t.Fatal("production accepted an empty DATABASE_URL")
	}
	if err := validateProductionDatabase("production", "postgresql://example"); err != nil {
		t.Fatalf("production rejected a configured DATABASE_URL: %v", err)
	}
	if err := validateProductionDatabase("development", ""); err != nil {
		t.Fatalf("development should allow SQLite: %v", err)
	}
}


// Concurrent retries carrying the same idempotency key must create one sale only.
func TestConcurrentSaleRetriesAreIdempotent(t *testing.T) {
	c := newTestClient(t, "")
	var b Branch
	var p Product
	c.expect(201, "POST", "/branches", m{"code": "IDEM", "name": "Idempotency"}, &b)
	c.expect(201, "POST", "/products", m{"sku": "IDEM-1", "name": "Idempotent item", "unit_price": 12}, &p)
	c.expect(201, "POST", "/stock/receive", m{"branch_id": b.ID, "product_id": p.ID, "quantity": 10}, nil)

	payload, err := json.Marshal(m{"branch_id": b.ID, "items": []m{{"product_id": p.ID, "quantity": 1}}})
	if err != nil { t.Fatal(err) }

	const retries = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	statuses := make(map[int]int)
	saleIDs := make(map[int64]bool)
	for i := 0; i < retries; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, c.base+"/sales", bytes.NewReader(payload))
			if err != nil { t.Errorf("build request: %v", err); return }
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "checkout-retry-001")
			resp, err := http.DefaultClient.Do(req)
			if err != nil { t.Errorf("send retry: %v", err); return }
			defer resp.Body.Close()
			var sale Sale
			if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK {
				if err := json.NewDecoder(resp.Body).Decode(&sale); err != nil { t.Errorf("decode sale: %v", err); return }
			}
			mu.Lock()
			defer mu.Unlock()
			statuses[resp.StatusCode]++
			if sale.ID > 0 { saleIDs[sale.ID] = true }
		}()
	}
	wg.Wait()

	if len(saleIDs) != 1 {
		t.Fatalf("concurrent retries created %d distinct sales, want exactly 1 (statuses: %v)", len(saleIDs), statuses)
	}
	if statuses[http.StatusCreated]+statuses[http.StatusOK] != retries {
		t.Fatalf("some retries failed unexpectedly: %v", statuses)
	}
	var sales []Sale
	c.expect(200, "GET", "/sales", nil, &sales)
	if len(sales) != 1 { t.Fatalf("persisted sales = %d, want 1", len(sales)) }
	var stock []StockOut
	c.expect(200, "GET", "/stock", nil, &stock)
	if len(stock) != 1 || stock[0].Quantity != 9 {
		t.Fatalf("stock after retries = %+v, want one unit deducted", stock)
	}
}

func TestStockBatchReceiptAndExpiryListing(t *testing.T) {
	c := newTestClient(t, "")
	var branch Branch
	var product Product
	c.expect(201, "POST", "/branches", m{"code":"BATCH1","name":"Batch branch"}, &branch)
	c.expect(201, "POST", "/products", m{"sku":"BATCH-SKU","name":"Perishable item","unit_price":12}, &product)

	var batch StockBatch
	c.expect(201, "POST", "/stock/batches", m{
		"branch_id":branch.ID,"product_id":product.ID,"batch_number":"LOT-001",
		"quantity":8,"expiry_date":time.Now().AddDate(0,0,5).Format("2006-01-02"),
	}, &batch)
	if batch.BatchNumber != "LOT-001" || batch.QuantityReceived != 8 || batch.QuantityRemaining != 8 {
		t.Fatalf("unexpected batch response: %+v", batch)
	}
	var inventory []StockOut
	c.expect(200, "GET", "/stock?branch_id="+itoa(branch.ID)+"&product_id="+itoa(product.ID), nil, &inventory)
	if len(inventory)!=1 || inventory[0].Quantity!=8 {
		t.Fatalf("aggregate stock not updated with batch: %+v",inventory)
	}
	c.expect(409, "POST", "/stock/batches", m{
		"branch_id":branch.ID,"product_id":product.ID,"batch_number":"LOT-001","quantity":2,
	}, nil)
	var expiring []StockBatch
	c.expect(200, "GET", "/stock/batches?expiring=true&days=10", nil, &expiring)
	if len(expiring)!=1 || expiring[0].ID!=batch.ID {
		t.Fatalf("expiry listing did not return received batch: %+v",expiring)
	}
	c.expect(422, "POST", "/stock/batches", m{
		"branch_id":branch.ID,"product_id":product.ID,"batch_number":"BAD-DATE","quantity":2,"expiry_date":"tomorrow",
	}, nil)
}


func TestStockBatchFEFOAndExpiredStockProtection(t *testing.T) {
	c := newTestClient(t, "")
	var branch Branch
	var product Product
	c.expect(201, "POST", "/branches", m{"code":"LOT-1","name":"Lot Branch"}, &branch)
	c.expect(201, "POST", "/products", m{"sku":"LOT-1","name":"Lot Product","unit_price":10,"cost_price":4}, &product)

	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	nextWeek := time.Now().AddDate(0, 0, 7).Format("2006-01-02")
	var first, second StockBatch
	c.expect(201, "POST", "/stock/batches", m{"branch_id":branch.ID,"product_id":product.ID,"batch_number":"LOT-EARLY","quantity":2,"expiry_date":tomorrow}, &first)
	c.expect(201, "POST", "/stock/batches", m{"branch_id":branch.ID,"product_id":product.ID,"batch_number":"LOT-LATE","quantity":3,"expiry_date":nextWeek}, &second)

	var sale Sale
	c.expect(201, "POST", "/sales", m{"branch_id":branch.ID,"items":[]m{{"product_id":product.ID,"quantity":3}}}, &sale)
	var batches []StockBatch
	c.expect(200, "GET", "/stock/batches?branch_id="+itoa(branch.ID)+"&product_id="+itoa(product.ID), nil, &batches)
	remaining := map[string]int64{}
	var batchTotal int64
	for _, batch := range batches {
		remaining[batch.BatchNumber] = batch.QuantityRemaining
		batchTotal += batch.QuantityRemaining
	}
	if remaining["LOT-EARLY"] != 0 || remaining["LOT-LATE"] != 2 || batchTotal != 2 {
		t.Fatalf("FEFO allocation was incorrect: %+v", batches)
	}

	// An expired lot cannot be sold when there is no untracked legacy stock.
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	var expiredProduct Product
	c.expect(201, "POST", "/products", m{"sku":"LOT-EXPIRED","name":"Expired Product","unit_price":5}, &expiredProduct)
	c.expect(201, "POST", "/stock/batches", m{"branch_id":branch.ID,"product_id":expiredProduct.ID,"batch_number":"LOT-OLD","quantity":2,"expiry_date":yesterday}, nil)
	c.expect(409, "POST", "/sales", m{"branch_id":branch.ID,"items":[]m{{"product_id":expiredProduct.ID,"quantity":1}}}, nil)
	var stock []StockOut
	c.expect(200, "GET", "/stock?branch_id="+itoa(branch.ID)+"&product_id="+itoa(expiredProduct.ID), nil, &stock)
	if len(stock) != 1 || stock[0].Quantity != 2 {
		t.Fatalf("rejected expired sale changed aggregate stock: %+v", stock)
	}
}


func TestStockBatchLineageAcrossReturnsAndTransfers(t *testing.T) {
	c := newTestClient(t, "")
	var source, destination Branch
	var product Product
	c.expect(201,"POST","/branches",m{"code":"LIN-A","name":"Lineage source"},&source)
	c.expect(201,"POST","/branches",m{"code":"LIN-B","name":"Lineage destination"},&destination)
	c.expect(201,"POST","/products",m{"sku":"LIN-001","name":"Lineage item","unit_price":20,"cost_price":8},&product)

	expiry := time.Now().AddDate(0,2,0).Format("2006-01-02")
	var batch StockBatch
	c.expect(201,"POST","/stock/batches",m{"branch_id":source.ID,"product_id":product.ID,"batch_number":"ORIGINAL-LOT","quantity":8,"expiry_date":expiry},&batch)

	var sale Sale
	c.expect(201,"POST","/sales",m{"branch_id":source.ID,"items":[]m{{"product_id":product.ID,"quantity":2}}},&sale)
	if len(sale.Items)!=1 { t.Fatalf("sale items missing: %+v",sale) }
	c.expect(201,"POST","/sales/"+itoa(sale.ID)+"/returns",m{
		"reason":"Customer returned unopened item","refund_method":"cash",
		"items":[]m{{"sale_item_id":sale.Items[0].ID,"quantity":1}},
	},nil)
	var sourceLots []StockBatch
	c.expect(200,"GET","/stock/batches?branch_id="+itoa(source.ID)+"&product_id="+itoa(product.ID),nil,&sourceLots)
	if len(sourceLots)!=1 || sourceLots[0].BatchNumber!="ORIGINAL-LOT" || sourceLots[0].QuantityRemaining!=7 || sourceLots[0].ExpiryDate==nil || *sourceLots[0].ExpiryDate!=expiry {
		t.Fatalf("return did not restore original lot: %+v",sourceLots)
	}
	var voidedSale Sale
	c.expect(201,"POST","/sales",m{"branch_id":source.ID,"items":[]m{{"product_id":product.ID,"quantity":1}}},&voidedSale)
	c.expect(200,"POST","/sales/"+itoa(voidedSale.ID)+"/void",nil,&voidedSale)
	c.expect(200,"GET","/stock/batches?branch_id="+itoa(source.ID)+"&product_id="+itoa(product.ID),nil,&sourceLots)
	if len(sourceLots)!=1 || sourceLots[0].BatchNumber!="ORIGINAL-LOT" || sourceLots[0].QuantityRemaining!=7 {
		t.Fatalf("void did not restore original lot: %+v",sourceLots)
	}

	var transfer StockTransfer
	c.expect(201,"POST","/stock/transfers",m{
		"from_branch_id":source.ID,"to_branch_id":destination.ID,"product_id":product.ID,"quantity":3,
	},&transfer)
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/approve",nil,nil)
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/dispatch",nil,nil)
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/receive",m{"quantity":2},nil)
	var destinationLots []StockBatch
	c.expect(200,"GET","/stock/batches?branch_id="+itoa(destination.ID)+"&product_id="+itoa(product.ID),nil,&destinationLots)
	if len(destinationLots)!=1 || destinationLots[0].BatchNumber!="ORIGINAL-LOT" || destinationLots[0].QuantityRemaining!=2 || destinationLots[0].ExpiryDate==nil || *destinationLots[0].ExpiryDate!=expiry {
		t.Fatalf("transfer did not preserve source lot identity/expiry: %+v",destinationLots)
	}
}
