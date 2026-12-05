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
	if err != nil { return err }
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ?`, shiftID, tenantIDFromRequest(r)))
	if err != nil { return err }
	return writeJSON(w, http.StatusCreated, shift)
}

func (s *Server) currentCashierShift(w http.ResponseWriter, r *http.Request) error {
	userID := cashierUserID(r)
	if userID <= 0 { return errf(http.StatusUnauthorized, "a signed-in cashier account is required") }
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE tenant_id = ? AND user_id = ? AND status = 'open' ORDER BY id DESC LIMIT 1`, tenantIDFromRequest(r), userID))
	if errors.Is(err, sql.ErrNoRows) { return writeJSON(w, http.StatusOK, map[string]any{"shift": nil}) }
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, map[string]any{"shift": shift})
}

func (s *Server) closeCashierShift(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil { return err }
	var in struct { ClosingCount float64 `json:"closing_count"` }
	if err := decode(w, r, &in); err != nil { return err }
	if !validMoney(in.ClosingCount) { return errf(http.StatusUnprocessableEntity, "closing_count must be non-negative") }
	userID := cashierUserID(r)
	res, err := s.db.Exec(`UPDATE cashier_shifts SET status = 'closed', closing_count_cents = ?, closed_at = ? WHERE id = ? AND tenant_id = ? AND user_id = ? AND status = 'open'`,
		toCents(in.ClosingCount), ts(time.Now()), id, tenantIDFromRequest(r), userID)
	if err != nil { return err }
	n, _ := res.RowsAffected()
	if n == 0 { return errf(http.StatusConflict, "open cashier shift not found") }
	shift, err := scanCashierShift(s.db.QueryRow(`SELECT `+shiftCols+` FROM cashier_shifts WHERE id = ? AND tenant_id = ?`, id, tenantIDFromRequest(r)))
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, shift)
}
