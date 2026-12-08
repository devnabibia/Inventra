package main

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type StockBatch struct {
	ID int64 `json:"id"`
	BranchID int64 `json:"branch_id"`
	ProductID int64 `json:"product_id"`
	ProductName string `json:"product_name"`
	SKU string `json:"sku"`
	SupplierID *int64 `json:"supplier_id"`
	SupplierName *string `json:"supplier_name"`
	BatchNumber string `json:"batch_number"`
	QuantityReceived int64 `json:"quantity_received"`
	QuantityRemaining int64 `json:"quantity_remaining"`
	ReceivedAt string `json:"received_at"`
	ExpiryDate *string `json:"expiry_date"`
	Notes *string `json:"notes"`
}

func scanStockBatch(rows *sql.Rows) (StockBatch, error) {
	var b StockBatch
	err := rows.Scan(&b.ID, &b.BranchID, &b.ProductID, &b.ProductName, &b.SKU,
		&b.SupplierID, &b.SupplierName, &b.BatchNumber, &b.QuantityReceived,
		&b.QuantityRemaining, &b.ReceivedAt, &b.ExpiryDate, &b.Notes)
	return b, err
}

const stockBatchSelect = `SELECT b.id,b.branch_id,b.product_id,p.name,p.sku,b.supplier_id,s.name,
	b.batch_number,b.quantity_received,b.quantity_remaining,b.received_at,
	CAST(b.expiry_date AS TEXT),b.notes
	FROM stock_batches b
	JOIN products p ON p.id=b.product_id AND p.tenant_id=b.tenant_id
	LEFT JOIN suppliers s ON s.id=b.supplier_id AND s.tenant_id=b.tenant_id`

func (s *Server) listStockBatches(w http.ResponseWriter, r *http.Request) error {
	p := newParams(r)
	branchID, productID := p.id("branch_id"), p.id("product_id")
	limit, offset := p.page(100, 1000)
	if p.err != nil { return p.err }
	tenant := tenantIDFromRequest(r)
	var wh where
	wh.add("b.tenant_id=?", tenant)
	wh.optID("b.branch_id", branchID)
	wh.optID("b.product_id", productID)
	if r.URL.Query().Get("expiring") == "true" {
		days := 30
		if raw := r.URL.Query().Get("days"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || n > 3650 { return errf(400, "days must be between 0 and 3650") }
			days = n
		}
		wh.add("b.expiry_date IS NOT NULL AND CAST(b.expiry_date AS TEXT) <= ? AND CAST(b.expiry_date AS TEXT) >= ?", time.Now().AddDate(0,0,days).Format("2006-01-02"), time.Now().Format("2006-01-02"))
	}
	out, err := queryAll(s.db, scanStockBatch, stockBatchSelect+wh.sql()+
		" ORDER BY CASE WHEN b.expiry_date IS NULL THEN 1 ELSE 0 END, b.expiry_date, b.id LIMIT ? OFFSET ?",
		append(wh.args, limit, offset)...)
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, out)
}

func (s *Server) receiveStockBatch(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		BranchID int64 `json:"branch_id"`
		ProductID int64 `json:"product_id"`
		SupplierID *int64 `json:"supplier_id"`
		BatchNumber string `json:"batch_number"`
		Quantity int64 `json:"quantity"`
		ExpiryDate string `json:"expiry_date"`
		Notes *string `json:"notes"`
	}
	if err := decode(w,r,&in); err != nil { return err }
	in.BatchNumber = strings.TrimSpace(in.BatchNumber)
	if in.BranchID < 1 || in.ProductID < 1 || in.Quantity < 1 || in.Quantity > 10000000 || in.BatchNumber == "" || len(in.BatchNumber) > 100 {
		return errf(422,"branch_id, product_id, batch_number and a quantity between 1 and 10000000 are required")
	}
	var expiry any
	if strings.TrimSpace(in.ExpiryDate) != "" {
		d, err := time.Parse("2006-01-02", strings.TrimSpace(in.ExpiryDate))
		if err != nil { return errf(422,"expiry_date must use YYYY-MM-DD") }
		expiry = d.Format("2006-01-02")
	}
	tenant := tenantIDFromRequest(r)
	var batchID, movementID int64
	err := withTx(s.db,func(tx dbtx) error {
		if _,err := activeBranch(tx,in.BranchID,tenant); err != nil { return err }
		if _,err := activeProduct(tx,in.ProductID,tenant); err != nil { return err }
		if in.SupplierID != nil {
			supplier,err := getSupplier(tx,*in.SupplierID,tenant)
			if err != nil { return err }
			if !supplier.IsActive { return errf(409,"supplier is inactive") }
		}
		now := ts(time.Now())
		var err error
		batchID,err = insertID(tx,databaseDialect(tx),`INSERT INTO stock_batches
			(tenant_id,branch_id,product_id,supplier_id,batch_number,quantity_received,quantity_remaining,received_at,expiry_date,notes,created_at)
			VALUES(?,?,?,?,?,?,?, ?,?,?,?)`,tenant,in.BranchID,in.ProductID,in.SupplierID,in.BatchNumber,in.Quantity,in.Quantity,now,expiry,in.Notes,now)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()),"unique") || strings.Contains(strings.ToLower(err.Error()),"duplicate") { return errf(409,"batch number already exists for this product and branch") }
			return err
		}
		movementID,err = changeStock(tx,tenant,in.BranchID,in.ProductID,in.Quantity,"receive","BATCH-"+in.BatchNumber,in.Notes)
		return err
	})
	if err != nil { return err }
	batch,err := queryAll(s.db,scanStockBatch,stockBatchSelect+" WHERE b.tenant_id=? AND b.id=?",tenant,batchID)
	if err != nil { return err }
	if len(batch)==0 { return errors.New("received batch could not be reloaded") }
	_ = movementID
	return writeJSON(w,http.StatusCreated,batch[0])
}
