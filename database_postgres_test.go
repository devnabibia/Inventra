package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestPostgresAPI(t *testing.T) {
	dsn := os.Getenv("INVENTRA_TEST_POSTGRES_URL")
	if dsn == "" { t.Skip("INVENTRA_TEST_POSTGRES_URL is not set") }
	raw, err := sql.Open("postgres", dsn)
	if err != nil { t.Fatal(err) }
	if err := raw.Ping(); err != nil { raw.Close(); t.Fatal(err) }
	defer raw.Close()
	db := &database{DB: raw, dialect: "postgres"}
	if err := ensureCommercialSchema(db); err != nil { t.Fatalf("initialize commercial schema: %v", err) }
	server := httptest.NewServer(newServerWithDB(db, "").routes())
	defer server.Close()
	client := &http.Client{Timeout: 20 * time.Second}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	payload := func(method, path, token, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, bytes.NewBufferString(body))
		if err != nil { t.Fatal(err) }
		req.Header.Set("Content-Type", "application/json")
		if token != "" { req.Header.Set("Authorization", "Bearer "+token) }
		res, err := client.Do(req)
		if err != nil { t.Fatal(err) }
		return res
	}
	read := func(res *http.Response, target any, want int) {
		t.Helper()
		defer res.Body.Close()
		if res.StatusCode != want { t.Fatalf("status=%d want=%d", res.StatusCode, want) }
		if target != nil {
			if err := json.NewDecoder(res.Body).Decode(target); err != nil { t.Fatal(err) }
		}
	}

	var registered struct { Token string `json:"token"` }
	res := payload(http.MethodPost, "/auth/register", "", fmt.Sprintf(
		`{"business_name":"CI Business %s","full_name":"CI Owner","email":"ci-%s@example.test","password":"postgres-ci-password"}`, suffix, suffix))
	read(res, &registered, http.StatusCreated)
	if registered.Token == "" { t.Fatal("registration returned an empty bearer token") }
	t.Log("registration passed")

	var branch Branch
	res = payload(http.MethodPost, "/branches", registered.Token, `{"code":"CI","name":"CI Branch"}`)
	read(res, &branch, http.StatusCreated)
	if branch.ID < 1 { t.Fatal("branch insert did not return a generated ID") }
	t.Log("branch creation passed")

	var destination Branch
	res = payload(http.MethodPost, "/branches", registered.Token, `{"code":"CI-DEST","name":"CI Destination"}`)
	read(res, &destination, http.StatusCreated)
	if destination.ID < 1 { t.Fatal("destination branch insert did not return a generated ID") }

	var product Product
	res = payload(http.MethodPost, "/products", registered.Token,
		fmt.Sprintf(`{"sku":"CI-%s","name":"CI Product","unit_price":12.5,"cost_price":7.25,"reorder_level":2}`, suffix))
	read(res, &product, http.StatusCreated)
	if product.ID < 1 { t.Fatal("product insert did not return a generated ID") }
	t.Log("product creation passed")

	// PostgreSQL stores is_active as an integer; exercise bool-to-integer updates.
	res = payload(http.MethodPatch, fmt.Sprintf("/products/%d", product.ID), registered.Token, `{"is_active":false}`)
	var updatedProduct Product
	read(res, &updatedProduct, http.StatusOK)
	if updatedProduct.IsActive { t.Fatal("product should be inactive after update") }
	res = payload(http.MethodPatch, fmt.Sprintf("/products/%d", product.ID), registered.Token, `{"is_active":true}`)
	read(res, &updatedProduct, http.StatusOK)
	if !updatedProduct.IsActive { t.Fatal("product should be active after reactivation") }
	t.Log("product active flag updates passed")

	res = payload(http.MethodPost, "/stock/receive", registered.Token,
		fmt.Sprintf(`{"branch_id":%d,"product_id":%d,"quantity":5,"reference":"CI"}`, branch.ID, product.ID))
	read(res, nil, http.StatusCreated)
	t.Log("stock receiving passed")

	res = payload(http.MethodPost, "/sales", registered.Token,
		fmt.Sprintf(`{"branch_id":%d,"items":[{"product_id":%d,"quantity":2}]}`, branch.ID, product.ID))
	var sale Sale
	read(res, &sale, http.StatusCreated)
	if sale.ID < 1 || sale.Total != 25 { t.Fatalf("unexpected sale: %+v", sale) }
	t.Log("sale creation passed")

	res = payload(http.MethodGet, "/stock", registered.Token, "")
	var stock []StockOut
	read(res, &stock, http.StatusOK)
	if len(stock) != 1 || stock[0].Quantity != 3 { t.Fatalf("unexpected stock after sale: %+v", stock) }
	t.Log("stock query passed")

	res = payload(http.MethodPost, "/stock/adjust", registered.Token,
		fmt.Sprintf(`{"branch_id":%d,"product_id":%d,"quantity_change":1,"note":"CI adjustment"}`, branch.ID, product.ID))
	read(res, nil, http.StatusCreated)
	t.Log("stock adjustment passed")

	res = payload(http.MethodPost, "/stock/transfer", registered.Token,
		fmt.Sprintf(`{"from_branch_id":%d,"to_branch_id":%d,"product_id":%d,"quantity":1,"note":"CI transfer"}`, branch.ID, destination.ID, product.ID))
	read(res, nil, http.StatusCreated)
	t.Log("stock transfer passed")

	res = payload(http.MethodGet, "/stock/movements", registered.Token, "")
	var movements []Movement
	read(res, &movements, http.StatusOK)
	if len(movements) < 4 { t.Fatalf("expected stock ledger movements, got %d", len(movements)) }
	t.Log("stock movement listing passed")

	res = payload(http.MethodGet, "/reports/sales-summary?group_by=day", registered.Token, "")
	var summary SalesSummary
	read(res, &summary, http.StatusOK)
	if summary.Totals.Orders != 1 || summary.Totals.Revenue != 25 { t.Fatalf("unexpected sales summary: %+v", summary.Totals) }
	t.Log("sales report passed")

	res = payload(http.MethodPost, fmt.Sprintf("/sales/%d/void", sale.ID), registered.Token, "")
	read(res, nil, http.StatusOK)
	t.Log("sale void passed")

	// Supplier, purchasing and physical stocktake workflows are also exercised
	// against PostgreSQL so CI validates both database dialects.
	var supplier Supplier
	res = payload(http.MethodPost, "/suppliers", registered.Token, `{"name":"CI Supplier","phone":"0700000000"}`)
	read(res, &supplier, http.StatusCreated)
	var order PurchaseOrder
	res = payload(http.MethodPost, "/purchase-orders", registered.Token, fmt.Sprintf(
		`{"supplier_id":%d,"branch_id":%d,"items":[{"product_id":%d,"quantity":2,"unit_cost":7.25}]}`, supplier.ID, branch.ID, product.ID))
	read(res, &order, http.StatusCreated)
	res = payload(http.MethodPost, fmt.Sprintf("/purchase-orders/%d/submit", order.ID), registered.Token, `{}`)
	read(res, &order, http.StatusOK)
	res = payload(http.MethodPost, fmt.Sprintf("/purchase-orders/%d/receive", order.ID), registered.Token,
		fmt.Sprintf(`{"items":[{"item_id":%d,"quantity":2}],"reference":"CI-GRN"}`, order.Items[0].ID))
	read(res, &order, http.StatusOK)
	if order.Status != "received" || order.Items[0].QuantityReceived != 2 { t.Fatalf("purchase order receive failed: %+v", order) }
	t.Log("supplier and purchase order workflow passed")

	var count Stocktake
	res = payload(http.MethodPost, "/stocktakes", registered.Token,
		fmt.Sprintf(`{"branch_id":%d,"items":[{"product_id":%d,"counted_quantity":6}]}`, branch.ID, product.ID))
	read(res, &count, http.StatusCreated)
	res = payload(http.MethodPost, fmt.Sprintf("/stocktakes/%d/apply", count.ID), registered.Token, `{}`)
	read(res, &count, http.StatusOK)
	if count.Status != "applied" || count.Items[0].CountedQuantity != 6 { t.Fatalf("stocktake apply failed: %+v", count) }
	t.Log("stocktake reconciliation passed")

	var customer Customer
	res = payload(http.MethodPost, "/customers", registered.Token, `{"name":"CI Customer","phone":"0712345678"}`)
	read(res, &customer, http.StatusCreated)
	res = payload(http.MethodPost, "/sales", registered.Token, fmt.Sprintf(
		`{"branch_id":%d,"customer_id":%d,"items":[{"product_id":%d,"quantity":1}]}`, branch.ID, customer.ID, product.ID))
	var customerSale Sale
	read(res, &customerSale, http.StatusCreated)
	if customerSale.CustomerID == nil || *customerSale.CustomerID != customer.ID { t.Fatalf("sale customer association missing: %+v", customerSale) }
	var customerList []Customer
	res = payload(http.MethodGet, "/customers", registered.Token, "")
	read(res, &customerList, http.StatusOK)
	if len(customerList) != 1 || customerList[0].SalesCount != 1 { t.Fatalf("customer listing/aggregate failed: %+v", customerList) }
	var customerHistory []*Sale
	res = payload(http.MethodGet, fmt.Sprintf("/customers/%d/sales", customer.ID), registered.Token, "")
	read(res, &customerHistory, http.StatusOK)
	if len(customerHistory) != 1 || customerHistory[0].ID != customerSale.ID { t.Fatalf("customer sales history failed: %+v", customerHistory) }
	t.Log("customer directory and linked sales history passed")

	var expense Expense
	res = payload(http.MethodPost, "/expenses", registered.Token, fmt.Sprintf(
		`{"branch_id":%d,"category":"Utilities","description":"CI electricity","amount":10,"spent_at":"%s"}`, branch.ID, time.Now().UTC().Format("2006-01-02")))
	read(res, &expense, http.StatusCreated)
	var finance map[string]any
	res = payload(http.MethodGet, "/reports/financial-summary", registered.Token, "")
	read(res, &finance, http.StatusOK)
	if finance["expenses"].(float64) != 10 || finance["expense_count"].(float64) != 1 { t.Fatalf("financial summary expense totals wrong: %+v", finance) }
	res = payload(http.MethodPost, fmt.Sprintf("/expenses/%d/void", expense.ID), registered.Token, "")
	read(res, &expense, http.StatusOK)
	if expense.VoidedAt == nil { t.Fatalf("expense void did not persist: %+v", expense) }
	t.Log("expense ledger and financial summary passed")

	var partialReturn SaleReturn
	res = payload(http.MethodPost, fmt.Sprintf("/sales/%d/returns", customerSale.ID), registered.Token,
		fmt.Sprintf(`{"reason":"CI partial return","refund_method":"mpesa","restock":true,"items":[{"sale_item_id":%d,"quantity":1}]}`, customerSale.Items[0].ID))
	read(res, &partialReturn, http.StatusCreated)
	if partialReturn.RefundAmount != 12.5 || !partialReturn.Restocked { t.Fatalf("partial return failed: %+v", partialReturn) }
	res = payload(http.MethodPost, fmt.Sprintf("/sales/%d/void", customerSale.ID), registered.Token, "")
	read(res, nil, http.StatusConflict)
	var returns []*SaleReturn
	res = payload(http.MethodGet, fmt.Sprintf("/sales/%d/returns", customerSale.ID), registered.Token, "")
	read(res, &returns, http.StatusOK)
	if len(returns) != 1 { t.Fatalf("return history failed: %+v", returns) }
	var returnFinance map[string]any
	res = payload(http.MethodGet, "/reports/financial-summary", registered.Token, "")
	read(res, &returnFinance, http.StatusOK)
	if returnFinance["refunds"].(float64) != 12.5 { t.Fatalf("financial summary omitted return: %+v", returnFinance) }
	t.Log("partial sales return and refund workflow passed")

	// Batch receipt and expiry filtering are exercised on PostgreSQL as well.
	var batchProduct Product
	res = payload(http.MethodPost, "/products", registered.Token,
		fmt.Sprintf(`{"sku":"BATCH-%s","name":"Expiry tracked product","unit_price":8}`, suffix))
	read(res, &batchProduct, http.StatusCreated)
	expiry := time.Now().UTC().AddDate(0, 0, 5).Format("2006-01-02")
	var batch StockBatch
	res = payload(http.MethodPost, "/stock/batches", registered.Token,
		fmt.Sprintf(`{"branch_id":%d,"product_id":%d,"batch_number":"LOT-%s","quantity":4,"expiry_date":"%s"}`, branch.ID, batchProduct.ID, suffix, expiry))
	read(res, &batch, http.StatusCreated)
	if batch.QuantityRemaining != 4 || batch.ExpiryDate == nil || *batch.ExpiryDate != expiry {
		t.Fatalf("unexpected PostgreSQL stock batch: %+v", batch)
	}
	var expiringBatches []StockBatch
	res = payload(http.MethodGet, "/stock/batches?expiring=true&days=10", registered.Token, "")
	read(res, &expiringBatches, http.StatusOK)
	foundBatch := false
	for _, candidate := range expiringBatches {
		if candidate.ID == batch.ID { foundBatch = true; break }
	}
	if !foundBatch { t.Fatalf("PostgreSQL expiry listing omitted received batch: %+v", expiringBatches) }
	t.Log("stock batch receipt and expiry listing passed")

	var loggedIn struct { Token string `json:"token"` }
	res = payload(http.MethodPost, "/auth/login", "", fmt.Sprintf(
		`{"email":"ci-%s@example.test","password":"postgres-ci-password"}`, suffix))
	read(res, &loggedIn, http.StatusOK)
	if loggedIn.Token == "" { t.Fatal("login returned an empty bearer token") }
	t.Log("login passed")

	res = payload(http.MethodGet, "/auth/me", loggedIn.Token, "")
	var identity authIdentity
	read(res, &identity, http.StatusOK)
	if identity.FullName != "CI Owner" { t.Fatalf("unexpected identity: %+v", identity) }
	t.Log("authenticated identity passed")

	res = payload(http.MethodPost, "/auth/logout", loggedIn.Token, "")
	read(res, nil, http.StatusNoContent)
	res = payload(http.MethodGet, "/auth/me", loggedIn.Token, "")
	read(res, nil, http.StatusUnauthorized)
	t.Log("logout and session revocation passed")
}
