package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"
	"strings"
)

type SaleItem struct {
	ID int64 `json:"id"`
	ProductID int64   `json:"product_id"`
	Quantity  int64   `json:"quantity"`
	UnitPrice float64 `json:"unit_price"` // price snapshot at time of sale
	UnitCost  float64 `json:"unit_cost"`  // cost snapshot, used for profit reporting
}

type SalePayment struct {
	Method string `json:"method"`
	Amount float64 `json:"amount"`
	Reference *string `json:"reference,omitempty"`
}

type Sale struct {
	Subtotal float64 `json:"subtotal"`
	Discount float64 `json:"discount"`
	Tax float64 `json:"tax"`
	ID int64 `json:"id"`
	BranchID int64 `json:"branch_id"`
	Customer *string `json:"customer"`
	CustomerID *int64 `json:"customer_id"`
	Status string `json:"status"`
	Total float64 `json:"total"`
	CreatedAt string `json:"created_at"`
	Items []SaleItem `json:"items"`
	Payments []SalePayment `json:"payments"`
}

const saleCols = `id, branch_id, customer, customer_id, status, subtotal_cents, discount_cents, tax_cents, total_cents, created_at`

func scanSale(sc scanner) (*Sale, error) {
	var s Sale
	var subtotal, discount, tax, total int64
	err := sc.Scan(&s.ID, &s.BranchID, &s.Customer, &s.CustomerID, &s.Status, &subtotal, &discount, &tax, &total, &s.CreatedAt)
	s.Subtotal, s.Discount, s.Tax, s.Total = money(subtotal), money(discount), money(tax), money(total)
	s.Items = []SaleItem{}
	s.Payments = []SalePayment{}
	return &s, err
}

// loadItems attaches line items to the given sales with a single query.
func loadItems(q dbtx, tenantID int64, sales []*Sale) error {
	if len(sales) == 0 {
		return nil
	}
	byID := make(map[int64]*Sale, len(sales))
	args := make([]any, 0, len(sales))
	for _, s := range sales {
		byID[s.ID] = s
		args = append(args, s.ID)
	}
	type row struct {
		saleID int64
		item   SaleItem
	}
	rows, err := queryAll(q, func(r *sql.Rows) (row, error) {
		var x row
		var price, cost int64
		err := r.Scan(&x.item.ID, &x.saleID, &x.item.ProductID, &x.item.Quantity, &price, &cost)
		x.item.UnitPrice, x.item.UnitCost = money(price), money(cost)
		return x, err
	}, `SELECT id, sale_id, product_id, quantity, unit_price_cents, unit_cost_cents
		FROM sale_items WHERE tenant_id = ? AND sale_id IN (`+placeholders(len(args))+`) ORDER BY id`, append([]any{tenantID}, args...)...)
	if err != nil {
		return err
	}
	for _, x := range rows {
		byID[x.saleID].Items = append(byID[x.saleID].Items, x.item)
	}
	return nil
}

func loadPayments(q dbtx, tenantID int64, sales []*Sale) error {
	if len(sales) == 0 { return nil }
	byID := make(map[int64]*Sale, len(sales))
	args := make([]any, 0, len(sales))
	for _, sale := range sales { byID[sale.ID] = sale; args = append(args, sale.ID) }
	type paymentRow struct { saleID int64; payment SalePayment }
	rows, err := queryAll(q, func(r *sql.Rows) (paymentRow, error) {
		var x paymentRow
		var amount int64
		err := r.Scan(&x.saleID, &x.payment.Method, &amount, &x.payment.Reference)
		x.payment.Amount = money(amount)
		return x, err
	}, `SELECT sale_id, method, amount_cents, reference FROM sale_payments WHERE tenant_id = ? AND sale_id IN (`+placeholders(len(args))+`) ORDER BY id`, append([]any{tenantID}, args...)...)
	if err != nil { return err }
	for _, row := range rows { byID[row.saleID].Payments = append(byID[row.saleID].Payments, row.payment) }
	return nil
}

func getSale(q dbtx, id, tenantID int64) (*Sale, error) {
	s, err := scanSale(q.QueryRow(`SELECT `+saleCols+` FROM sales WHERE id = ? AND tenant_id = ?`, id, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errf(http.StatusNotFound, "sale %d not found", id)
	}
	if err != nil {
		return nil, err
	}
	if err := loadItems(q, tenantID, []*Sale{s}); err != nil { return nil, err }
	return s, loadPayments(q, tenantID, []*Sale{s})
}

func (s *Server) createSale(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		BranchID int64   `json:"branch_id"`
		Customer *string `json:"customer"`
		CustomerID *int64 `json:"customer_id"`
		Items    []struct {
			ProductID int64 `json:"product_id"`
			Quantity  int64 `json:"quantity"`
		} `json:"items"`
		Payments []struct { Method string `json:"method"`; Amount float64 `json:"amount"`; Reference *string `json:"reference"` } `json:"payments"`
		ShiftID int64 `json:"shift_id"`
		DiscountCents int64 `json:"discount_cents"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idempotencyKey) > 128 {
		return errf(http.StatusUnprocessableEntity, "Idempotency-Key must be at most 128 characters")
	}
	requestBytes, err := json.Marshal(in)
	if err != nil { return err }
	requestDigest := sha256.Sum256(requestBytes)
	requestHash := hex.EncodeToString(requestDigest[:])
	if idempotencyKey != "" {
		var existingID int64
		var existingHash string
		err := s.db.QueryRow(`SELECT sale_id, request_hash FROM sale_idempotency WHERE tenant_id = ? AND idempotency_key = ?`, tenantIDFromRequest(r), idempotencyKey).Scan(&existingID, &existingHash)
		if err == nil {
			if existingHash != "" && existingHash != requestHash {
				return errf(http.StatusConflict, "Idempotency-Key was already used for a different checkout")
			}
			existing, getErr := getSale(s.db, existingID, tenantIDFromRequest(r))
			if getErr != nil { return getErr }
			return writeJSON(w, http.StatusOK, existing)
		}
		if !errors.Is(err, sql.ErrNoRows) { return err }
	}
	if len(in.Items) == 0 {
		return errf(http.StatusUnprocessableEntity, "items must contain at least one line")
	}
	// Merge duplicate product lines, preserving first-seen order.
	qty := map[int64]int64{}
	var order []int64
	for _, it := range in.Items {
		if it.Quantity <= 0 {
			return errf(http.StatusUnprocessableEntity, "item quantity must be > 0")
		}
		if _, seen := qty[it.ProductID]; !seen {
			order = append(order, it.ProductID)
		}
		if it.Quantity > math.MaxInt64-qty[it.ProductID] {
			return errf(http.StatusUnprocessableEntity, "combined item quantity is too large")
		}
		qty[it.ProductID] += it.Quantity
	}

	var saleID int64
	// Everything happens in one transaction: if any line lacks stock, nothing is saved.
	err = withTx(s.db, func(tx dbtx) error {
		if _, err := activeBranch(tx, in.BranchID, tenantIDFromRequest(r)); err != nil {
			return err
		}
		var customerID any
		if in.CustomerID != nil {
			if *in.CustomerID < 1 { return errf(http.StatusUnprocessableEntity, "customer_id must be positive") }
			customer, err := getCustomer(tx, *in.CustomerID, tenantIDFromRequest(r))
			if err != nil { return err }
			if !customer.IsActive { return errf(http.StatusConflict, "customer is inactive") }
			in.Customer = &customer.Name
			customerID = *in.CustomerID
		}
		newSaleID, err := insertID(tx, databaseDialect(tx), `INSERT INTO sales(branch_id, customer, customer_id, created_at, tenant_id) VALUES (?, ?, ?, ?, ?)`,
			in.BranchID, in.Customer, customerID, ts(time.Now()), tenantIDFromRequest(r))
		if err != nil { return err }
		saleID = newSaleID

		var subtotal int64
		for _, pid := range order {
			n := qty[pid]
			p, err := activeProduct(tx, pid, tenantIDFromRequest(r))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO sale_items(sale_id, product_id, quantity, unit_price_cents, unit_cost_cents, tenant_id)
				VALUES (?, ?, ?, ?, ?, ?)`, saleID, pid, n, p.unitCents, p.costCents, tenantIDFromRequest(r)); err != nil {
				return err
			}
			if _, err := changeStock(tx, tenantIDFromRequest(r), in.BranchID, pid, -n, "sale", fmt.Sprintf("SALE-%d", saleID), nil); err != nil {
				return err
			}
			if p.unitCents > 0 && n > math.MaxInt64/p.unitCents {
				return errf(http.StatusUnprocessableEntity, "sale total is too large")
			}
			lineTotal := n * p.unitCents
			if lineTotal > math.MaxInt64-subtotal {
				return errf(http.StatusUnprocessableEntity, "sale subtotal is too large")
			}
			subtotal += lineTotal
		}
		if in.DiscountCents < 0 || in.DiscountCents > subtotal {
			return errf(http.StatusUnprocessableEntity, "discount_cents must be between zero and the sale subtotal")
		}
		taxRateBps, err := tenantTaxRateBps(tx, tenantIDFromRequest(r))
		if err != nil { return err }
		taxable := subtotal - in.DiscountCents
		if taxRateBps > 0 && taxable > (math.MaxInt64-5000)/int64(taxRateBps) {
			return errf(http.StatusUnprocessableEntity, "sale tax is too large")
		}
		tax := (taxable*int64(taxRateBps) + 5000) / 10000
		if taxable > math.MaxInt64-tax {
			return errf(http.StatusUnprocessableEntity, "sale total is too large")
		}
		total := taxable + tax
		_, err = tx.Exec(`UPDATE sales SET subtotal_cents = ?, discount_cents = ?, tax_cents = ?, total_cents = ? WHERE id = ? AND tenant_id = ?`, subtotal, in.DiscountCents, tax, total, saleID, tenantIDFromRequest(r))
		if err != nil { return err }
		payments := in.Payments
		if len(payments) == 0 { payments = []struct { Method string `json:"method"`; Amount float64 `json:"amount"`; Reference *string `json:"reference"` }{{Method:"cash", Amount:money(total)}} }
		var paid int64
		for _, payment := range payments {
			method := strings.ToLower(strings.TrimSpace(payment.Method))
			if method != "cash" && method != "mpesa" && method != "card" { return errf(http.StatusUnprocessableEntity, "payment method must be cash, mpesa or card") }
			if !validMoney(payment.Amount) || toCents(payment.Amount) <= 0 { return errf(http.StatusUnprocessableEntity, "payment amount must be greater than zero") }
			if payment.Reference != nil && len(strings.TrimSpace(*payment.Reference)) > 120 { return errf(http.StatusUnprocessableEntity, "payment reference must be at most 120 characters") }
			paymentCents := toCents(payment.Amount)
			if paymentCents > math.MaxInt64-paid {
				return errf(http.StatusUnprocessableEntity, "payment total is too large")
			}
			paid += paymentCents
		}
		if paid != total { return errf(http.StatusUnprocessableEntity, "payment amounts must add up exactly to the sale total") }
		var shiftValue any
		if in.ShiftID > 0 {
			userID := cashierUserID(r)
			var open int
			lockClause := ""
			if databaseDialect(tx) == "postgres" { lockClause = " FOR UPDATE" }
			if err := tx.QueryRow(`SELECT 1 FROM cashier_shifts WHERE id = ? AND tenant_id = ? AND branch_id = ? AND user_id = ? AND status = 'open'`+lockClause, in.ShiftID, tenantIDFromRequest(r), in.BranchID, userID).Scan(&open); err != nil {
				if errors.Is(err, sql.ErrNoRows) { return errf(http.StatusConflict, "cashier shift is not open for this branch and user") }
				return err
			}
			shiftValue = in.ShiftID
		}
		for _, payment := range payments {
			if err := consumePaymentIntent(tx, tenantIDFromRequest(r), saleID,
				strings.ToLower(strings.TrimSpace(payment.Method)), toCents(payment.Amount), payment.Reference); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO sale_payments(tenant_id, sale_id, cashier_shift_id, method, amount_cents, reference, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, tenantIDFromRequest(r), saleID, shiftValue, strings.ToLower(strings.TrimSpace(payment.Method)), toCents(payment.Amount), payment.Reference, ts(time.Now())); err != nil { return err }
		}
		if idempotencyKey != "" {
			if _, err := tx.Exec(`INSERT INTO sale_idempotency(tenant_id,idempotency_key,sale_id,request_hash,created_at) VALUES (?,?,?,?,?)`, tenantIDFromRequest(r), idempotencyKey, saleID, requestHash, ts(time.Now())); err != nil { return err }
		}
		return nil
	})
	if err != nil {
		// A concurrent retry may win the unique idempotency key after our
		// transaction began. Return that committed sale instead of duplicating it.
		if idempotencyKey != "" {
			var existingID int64
			var existingHash string
			if lookupErr := s.db.QueryRow(`SELECT sale_id, request_hash FROM sale_idempotency WHERE tenant_id = ? AND idempotency_key = ?`, tenantIDFromRequest(r), idempotencyKey).Scan(&existingID, &existingHash); lookupErr == nil {
				if existingHash != "" && existingHash != requestHash {
					return errf(http.StatusConflict, "Idempotency-Key was already used for a different checkout")
				}
				existing, getErr := getSale(s.db, existingID, tenantIDFromRequest(r))
				if getErr != nil { return getErr }
				return writeJSON(w, http.StatusOK, existing)
			}
		}
		return err
	}
	sale, err := getSale(s.db, saleID, tenantIDFromRequest(r))
	if err != nil {
		return err
	}
	status := http.StatusCreated
	if idempotencyKey != "" { status = http.StatusCreated }
	return writeJSON(w, status, sale)
}


func (s *Server) getSaleByIdempotencyKey(w http.ResponseWriter, r *http.Request) error {
    key := strings.TrimSpace(r.PathValue("key"))
    if key == "" || len(key) > 128 {
        return errf(http.StatusUnprocessableEntity, "idempotency key must be between 1 and 128 characters")
    }
    var saleID int64
    err := s.db.QueryRow(`SELECT sale_id FROM sale_idempotency WHERE tenant_id = ? AND idempotency_key = ?`,
        tenantIDFromRequest(r), key).Scan(&saleID)
    if errors.Is(err, sql.ErrNoRows) {
        return errf(http.StatusNotFound, "no sale found for this idempotency key")
    }
    if err != nil { return err }
    sale, err := getSale(s.db, saleID, tenantIDFromRequest(r))
    if err != nil { return err }
    return writeJSON(w, http.StatusOK, sale)
}

func (s *Server) listSales(w http.ResponseWriter, r *http.Request) error {
	p := newParams(r)
	branchID := p.id("branch_id")
	status := p.enum("status", "", "completed", "voided")
	lo, hi := p.dateRange()
	limit, offset := p.page(50, 500)
	if p.err != nil {
		return p.err
	}
	var wh where
	wh.add("tenant_id = ?", tenantIDFromRequest(r))
	wh.optID("branch_id", branchID)
	if status != "" {
		wh.add("status = ?", status)
	}
	wh.add("created_at >= ? AND created_at < ?", lo, hi)
	sales, err := queryAll(s.db, func(r *sql.Rows) (*Sale, error) { return scanSale(r) },
		`SELECT `+saleCols+` FROM sales`+wh.sql()+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(wh.args, limit, offset)...)
	if err != nil {
		return err
	}
	if err := loadItems(s.db, tenantIDFromRequest(r), sales); err != nil { return err }
	if err := loadPayments(s.db, tenantIDFromRequest(r), sales); err != nil { return err }
	return writeJSON(w, http.StatusOK, sales)
}

func (s *Server) getSaleH(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	sale, err := getSale(s.db, id, tenantIDFromRequest(r))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, sale)
}

// voidSale cancels a sale and returns its items to the selling branch's stock.
func (s *Server) voidSale(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	err = withTx(s.db, func(tx dbtx) error {
		if err := lockSaleForUpdate(tx, databaseDialect(tx), id, tenantIDFromRequest(r)); err != nil { return err }
		sale, err := getSale(tx, id, tenantIDFromRequest(r))
		if err != nil {
			return err
		}
		var returnCount int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sale_returns WHERE tenant_id=? AND sale_id=?`, tenantIDFromRequest(r), id).Scan(&returnCount); err != nil { return err }
		if returnCount > 0 { return errf(http.StatusConflict, "a sale with recorded returns cannot be voided; return the remaining items separately") }
		// The status guard makes a double-void impossible even under concurrency.
		res, err := tx.Exec(`UPDATE sales SET status = 'voided' WHERE id = ? AND tenant_id = ? AND status = 'completed'`, id, tenantIDFromRequest(r))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errf(http.StatusConflict, "sale %d is already voided", id)
		}
		for _, it := range sale.Items {
			if _, err := changeStock(tx, tenantIDFromRequest(r), sale.BranchID, it.ProductID, it.Quantity, "void", fmt.Sprintf("SALE-%d", id), nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	sale, err := getSale(s.db, id, tenantIDFromRequest(r))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, sale)
}
