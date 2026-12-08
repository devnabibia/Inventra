package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// syncStockBatches keeps the lot register aligned with the aggregate stock
// ledger. Legacy inventory that predates lot tracking remains unallocated;
// new positive movements are recorded as explicit non-expiring adjustment
// lots, while issues consume existing lots in FEFO order.
func syncStockBatches(q dbtx, tenantID, branchID, productID, delta int64, movementType, reference string, note *string, stockBefore int64) error {
	if delta == 0 || movementType == "batch_receive" {
		// "receive" is handled by the receiving endpoint, which creates the
		// corresponding lot before updating aggregate stock.
		return nil
	}
	if delta > 0 {
		if movementType == "sale_return" || movementType == "void" {
			return restoreBatchStock(q, tenantID, branchID, productID, delta, movementType, reference, note)
		}
		if movementType == "transfer_in" {
			transferID, found, err := transferIDFromReference(q, tenantID, reference)
			if err != nil { return err }
			if found {
				received, err := receiveTransferBatchAllocations(q, tenantID, transferID, branchID, productID, delta, reference)
				if err != nil { return err }
				if received < delta {
					remaining := delta-received
					now := ts(time.Now())
					batchNumber := fmt.Sprintf("AUTO-%d", time.Now().UnixNano())
					_, err = q.Exec(`INSERT INTO stock_batches
						(tenant_id,branch_id,product_id,batch_number,quantity_received,quantity_remaining,received_at,notes,created_at)
						VALUES(?,?,?,?,?,?,?,?,?)`,tenantID,branchID,productID,batchNumber,remaining,remaining,now,"Transferred legacy/untracked stock from "+reference,now)
					return err
				}
				return nil
			}
		}
		batchNote := "Automatically recorded from " + movementType + " movement"
		if strings.TrimSpace(reference) != "" {
			batchNote += " " + strings.TrimSpace(reference)
		}
		if note != nil && strings.TrimSpace(*note) != "" {
			batchNote += ": " + strings.TrimSpace(*note)
		}
		batchNumber := fmt.Sprintf("AUTO-%d", time.Now().UnixNano())
		now := ts(time.Now())
		_, err := q.Exec(`INSERT INTO stock_batches
			(tenant_id,branch_id,product_id,batch_number,quantity_received,quantity_remaining,received_at,notes,created_at)
			VALUES(?,?,?,?,?,?,?, ?,?)`, tenantID, branchID, productID, batchNumber, delta, delta, now, batchNote, now)
		if err != nil {
			return err
		}
		return nil
	}

	needed := -delta
	type lot struct {
		id int64
		remaining int64
	}
	// A batch may be consumed only once per transaction. PostgreSQL row locks
	// prevent concurrent checkouts from allocating the same units.
	lock := ""
	if databaseDialect(q) == "postgres" {
		lock = " FOR UPDATE"
	}
	rows, err := q.Query(`SELECT id,quantity_remaining FROM stock_batches
		WHERE tenant_id=? AND branch_id=? AND product_id=? AND quantity_remaining>0
		ORDER BY CASE WHEN expiry_date IS NULL THEN 1 ELSE 0 END, expiry_date, received_at, id`+lock,
		tenantID, branchID, productID)
	if err != nil {
		return err
	}
	lots := make([]lot, 0)
	var trackedTotal int64
	for rows.Next() {
		var item lot
		if err := rows.Scan(&item.id, &item.remaining); err != nil {
			rows.Close()
			return err
		}
		lots = append(lots, item)
		trackedTotal += item.remaining
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	untracked := stockBefore - trackedTotal
	if untracked < 0 {
		untracked = 0
	}
	remaining := needed
	transferID, isTransfer, err := transferIDFromReference(q, tenantID, reference)
	if err != nil { return err }
	var saleItemID int64
	if saleID, ok := saleIDFromReference(reference); ok {
		_ = q.QueryRow(`SELECT id FROM sale_items WHERE tenant_id=? AND sale_id=? AND product_id=?`,tenantID,saleID,productID).Scan(&saleItemID)
	}
	today := time.Now().Format("2006-01-02")
	for _, item := range lots {
		if remaining == 0 {
			break
		}
		// POS sales must not issue expired inventory. Other stock movements
		// (e.g. write-offs and adjustments) may consume expired lots.
		if movementType == "sale" {
			var expiry sql.NullString
			if err := q.QueryRow(`SELECT CAST(expiry_date AS TEXT) FROM stock_batches WHERE tenant_id=? AND id=?`, tenantID, item.id).Scan(&expiry); err != nil {
				return err
			}
			if expiry.Valid && expiry.String < today {
				continue
			}
		}
		take := item.remaining
		if take > remaining {
			take = remaining
		}
		if movementType == "sale" && saleItemID > 0 {
			if err := recordSaleBatchAllocation(q,tenantID,saleItemID,item.id,take); err != nil { return err }
		}
		if movementType == "transfer_out" && isTransfer {
			if err := recordTransferBatchDispatch(q,tenantID,transferID,item.id,take); err != nil { return err }
		}
		res, err := q.Exec(`UPDATE stock_batches SET quantity_remaining=quantity_remaining-?
			WHERE tenant_id=? AND id=? AND quantity_remaining>=?`, take, tenantID, item.id, take)
		if err != nil {
			return err
		}
		changed, _ := res.RowsAffected()
		if changed == 0 {
			return errf(http.StatusConflict, "stock batch changed during allocation; retry the movement")
		}
		remaining -= take
	}
	if remaining > untracked {
		if movementType == "sale" {
			return errf(http.StatusConflict, "insufficient non-expired batch stock for product %d at branch %d", productID, branchID)
		}
		return errf(http.StatusConflict, "batch quantities do not reconcile with stock for product %d at branch %d", productID, branchID)
	}
	return nil
}
