package main

import (
	"database/sql"
	"errors"
	"net/http"
	"time"
)

type CashierShift struct {
	ID             int64    `json:"id"`
	BranchID       int64    `json:"branch_id"`
	UserID         int64    `json:"user_id"`
	Status         string   `json:"status"`
	OpeningFloat   float64  `json:"opening_float"`
	ClosingCount   *float64 `json:"closing_count,omitempty"`
	CashSales      float64  `json:"cash_sales"`
	MpesaSales     float64  `json:"mpesa_sales"`
	CardSales      float64  `json:"card_sales"`
	ExpectedCash   float64  `json:"expected_cash"`
	Difference     *float64 `json:"cash_difference,omitempty"`
	OpenedAt       string   `json:"opened_at"`
	ClosedAt       *string  `json:"closed_at,omitempty"`
}

func scanCashierShift(sc scanner) (*CashierShift, error) {
	var x CashierShift
	var opening int64
	var closing sql.NullInt64
	var closed sql.NullString
	err := sc.Scan(&x.ID, &x.BranchID, &x.UserID, &x.Status, &opening, &closing, &x.OpenedAt, &closed)
	x.OpeningFloat = money(opening)
	if closing.Valid { v := money(closing.Int64); x.ClosingCount = &v }
	if closed.Valid { v := closed.String; x.ClosedAt = &v }
	return &x, err
}

const shiftCols = `id, branch_id, user_id, status, opening_float_cents, closing_count_cents, opened_at, closed_at`

func cashierUserID(r *http.Request) int64 {
	if identity, ok := r.Context().Value(requestIdentityKey{}).(authIdentity); ok { return identity.UserID }
	return 0
}

func addShiftTotals(q dbtx, tenantID int64, shift *CashierShift) error {
	var cash, mpesa, card int64
	err := q.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN p.method = 'cash' THEN p.amount_cents ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN p.method = 'mpesa' THEN p.amount_cents ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN p.method = 'card' THEN p.amount_cents ELSE 0 END), 0)
		FROM sale_payments p JOIN sales s ON s.id = p.sale_id AND s.tenant_id = p.tenant_id
		WHERE p.tenant_id = ? AND p.cashier_shift_id = ? AND s.status = 'completed'`,
		tenantID, shift.ID).Scan(&cash, &mpesa, &card)
	if err != nil { return err }
	shift.CashSales, shift.MpesaSales, shift.CardSales = money(cash), money(mpesa), money(card)
	shift.ExpectedCash = shift.OpeningFloat + shift.CashSales
	if shift.ClosingCount != nil {
		difference := *shift.ClosingCount - shift.ExpectedCash
		shift.Difference = &difference
	}
	return nil
}

func (s *Server) openCashierShift(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		BranchID int64   `json:"branch_id"`
		OpeningFloat float64 `json:"opening_float"`
	}
	if err := decode(w, r, &in); err != nil { return err }
	if in.BranchID <= 0 || !validMoney(in.OpeningFloat) { return errf(http.StatusUnprocessableEntity, "branch_id and a non-negative opening_float are required") }
	userID := cashierUserID(r)
	if userID <= 0 { return errf(http.StatusUnauthorized, "a signed-in cashier account is required") }
	var shiftID int64
	err := withTx(s.db, func(tx dbtx) error {
		if _, err := activeBranch(tx, in.BranchID, tenantIDFromRequest(r)); err != nil { return err }
		var existing int64
		err := tx.QueryRow(`SELECT id FROM cashier_shifts WHERE tenant_id = ? AND user_id = ? AND status = 'open' LIMIT 1`, tenantIDFromRequest(r), userID).Scan(&existing)
		if err == nil { return errf(http.StatusConflict, "you already have an open cashier shift") }
		if !errors.Is(err, sql.ErrNoRows) { return err }
		id, err := insertID(tx, databaseDialect(tx), `INSERT INTO cashier_shifts(tenant_id, branch_id, user_id, status, opening_float_cents, opened_at) VALUES (?, ?, ?, 'open', ?, ?)`,
			tenantIDFromRequest(r), in.BranchID, userID, toCents(in.OpeningFloat), ts(time.Now()))
		shiftID = id
		return err
	})
	if err != nil {
		// The partial unique index is the final authority when two devices open
		// a shift at the same time. Convert the losing insert into a stable 409.
		var existing int64
		lookupErr := s.db.QueryRow(`SELECT id FROM cashier_shifts WHERE tenant_id = ? AND user_id = ? AND status = 'open' LIMIT 1`, tenantIDFromRequest(r), userID).Scan(&existing)
		if lookupErr == nil { return errf(http.StatusConflict, "you already have an open cashier shift") }
		return err
	}
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ?`, shiftID, tenantIDFromRequest(r)))
	if err != nil { return err }
	if err := addShiftTotals(s.db, tenantIDFromRequest(r), shift); err != nil { return err }
	return writeJSON(w, http.StatusCreated, shift)
}

func (s *Server) currentCashierShift(w http.ResponseWriter, r *http.Request) error {
	userID := cashierUserID(r)
	if userID <= 0 { return errf(http.StatusUnauthorized, "a signed-in cashier account is required") }
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE tenant_id = ? AND user_id = ? AND status = 'open' ORDER BY id DESC LIMIT 1`, tenantIDFromRequest(r), userID))
	if errors.Is(err, sql.ErrNoRows) { return writeJSON(w, http.StatusOK, map[string]any{"shift": nil}) }
	if err != nil { return err }
	if err := addShiftTotals(s.db, tenantIDFromRequest(r), shift); err != nil { return err }
	return writeJSON(w, http.StatusOK, map[string]any{"shift": shift})
}


func (s *Server) cashierShiftReport(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil { return err }
	tenantID, userID := tenantIDFromRequest(r), cashierUserID(r)
	var shift *CashierShift
	if roleFromRequest(r) == "owner" || roleFromRequest(r) == "manager" {
		shift, err = scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ?`, id, tenantID))
	} else {
		shift, err = scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ? AND user_id = ?`, id, tenantID, userID))
	}
	if errors.Is(err, sql.ErrNoRows) { return errf(http.StatusNotFound, "cashier shift not found") }
	if err != nil { return err }
	if err := addShiftTotals(s.db, tenantID, shift); err != nil { return err }
	sales, err := queryAll(s.db, func(rows *sql.Rows) (*Sale, error) { return scanSale(rows) },
		`SELECT `+saleCols+` FROM sales s WHERE s.tenant_id = ? AND EXISTS (SELECT 1 FROM sale_payments p WHERE p.tenant_id = s.tenant_id AND p.sale_id = s.id AND p.cashier_shift_id = ?) ORDER BY s.id DESC`,
		tenantID, id)
	if err != nil { return err }
	if err := loadItems(s.db, tenantID, sales); err != nil { return err }
	if err := loadPayments(s.db, tenantID, sales); err != nil { return err }
	return writeJSON(w, http.StatusOK, map[string]any{"shift": shift, "sales": sales, "transaction_count": len(sales)})
}

func (s *Server) closeCashierShift(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil { return err }
	var in struct { ClosingCount float64 `json:"closing_count"` }
	if err := decode(w, r, &in); err != nil { return err }
	if !validMoney(in.ClosingCount) { return errf(http.StatusUnprocessableEntity, "closing_count must be non-negative") }
	userID := cashierUserID(r)
	err = withTx(s.db, func(tx dbtx) error {
		res, err := tx.Exec(`UPDATE cashier_shifts SET status = 'closed', closing_count_cents = ?, closed_at = ? WHERE id = ? AND tenant_id = ? AND user_id = ? AND status = 'open'`,
			toCents(in.ClosingCount), ts(time.Now()), id, tenantIDFromRequest(r), userID)
		if err != nil { return err }
		n, _ := res.RowsAffected()
		if n == 0 { return errf(http.StatusConflict, "open cashier shift not found") }
		return nil
	})
	if err != nil { return err }
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ?`, id, tenantIDFromRequest(r)))
	if err != nil { return err }
	if err := addShiftTotals(s.db, tenantIDFromRequest(r), shift); err != nil { return err }
	return writeJSON(w, http.StatusOK, shift)
}
