package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type batchLineageLot struct {
	ID int64
	Number string
	Expiry sql.NullString
	Remaining int64
}

func saleIDFromReference(reference string) (int64, bool) {
	value := strings.TrimPrefix(reference, "SALE-")
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0 && value != reference
}

func transferIDFromReference(q dbtx, tenant int64, reference string) (int64, bool, error) {
	var id int64
	err := q.QueryRow(`SELECT id FROM stock_transfers WHERE tenant_id=? AND transfer_number=?`, tenant, reference).Scan(&id)
	if err == sql.ErrNoRows { return 0, false, nil }
	if err != nil { return 0, false, err }
	return id, true, nil
}

func loadBatchLineageLots(q dbtx, tenant, branch, product int64, lock bool) ([]batchLineageLot, error) {
	clause := ""
	if lock && databaseDialect(q) == "postgres" { clause = " FOR UPDATE" }
	rows, err := q.Query(`SELECT id,batch_number,CAST(expiry_date AS TEXT),quantity_remaining
		FROM stock_batches WHERE tenant_id=? AND branch_id=? AND product_id=? AND quantity_remaining>0
		ORDER BY CASE WHEN expiry_date IS NULL THEN 1 ELSE 0 END,expiry_date,received_at,id`+clause,
		tenant,branch,product)
	if err != nil { return nil, err }
	defer rows.Close()
	out := make([]batchLineageLot,0)
	for rows.Next() {
		var item batchLineageLot
		if err := rows.Scan(&item.ID,&item.Number,&item.Expiry,&item.Remaining); err != nil { return nil,err }
		out = append(out,item)
	}
	return out,rows.Err()
}

// recordSaleBatchAllocation ties each consumed lot to its immutable sale line.
func recordSaleBatchAllocation(q dbtx, tenant, saleItemID, batchID, quantity int64) error {
	if quantity <= 0 { return nil }
	_,err:=q.Exec(`INSERT INTO sale_batch_allocations
		(tenant_id,sale_item_id,batch_id,quantity_allocated,quantity_restored)
		VALUES(?,?,?,?,0)
		ON CONFLICT(tenant_id,sale_item_id,batch_id) DO UPDATE
		SET quantity_allocated=sale_batch_allocations.quantity_allocated+EXCLUDED.quantity_allocated`,
		tenant,saleItemID,batchID,quantity)
	return err
}

func allocateSaleBatch(q dbtx, tenant, product int64, reference string, batchID, quantity int64) error {
	saleID,ok:=saleIDFromReference(reference)
	if !ok { return nil }
	var saleItemID int64
	err:=q.QueryRow(`SELECT id FROM sale_items WHERE tenant_id=? AND sale_id=? AND product_id=?`,tenant,saleID,product).Scan(&saleItemID)
	if err==sql.ErrNoRows { return nil }
	if err!=nil{return err}
	return recordSaleBatchAllocation(q,tenant,saleItemID,batchID,quantity)
}

func restoreSaleBatchAllocations(q dbtx, tenant, branch, product, quantity int64, movementType, reference string) (int64,error) {
	type target struct { saleItemID int64; quantity int64 }
	targets:=make([]target,0)
	if movementType=="void" {
		saleID,ok:=saleIDFromReference(reference);if !ok{return 0,nil}
		rows,err:=q.Query(`SELECT id,quantity FROM sale_items WHERE tenant_id=? AND sale_id=? AND product_id=? ORDER BY id`,tenant,saleID,product)
		if err!=nil{return 0,err}
		for rows.Next(){var t target;if err:=rows.Scan(&t.saleItemID,&t.quantity);err!=nil{rows.Close();return 0,err};targets=append(targets,t)}
		if err:=rows.Err();err!=nil{rows.Close();return 0,err}
		rows.Close()
	} else {
		rows,err:=q.Query(`SELECT ri.sale_item_id,ri.quantity FROM sale_return_items ri
			JOIN sale_returns sr ON sr.id=ri.return_id AND sr.tenant_id=ri.tenant_id
			WHERE sr.tenant_id=? AND sr.return_number=? AND ri.product_id=? ORDER BY ri.id`,tenant,reference,product)
		if err!=nil{return 0,err}
		for rows.Next(){var t target;if err:=rows.Scan(&t.saleItemID,&t.quantity);err!=nil{rows.Close();return 0,err};targets=append(targets,t)}
		if err:=rows.Err();err!=nil{rows.Close();return 0,err}
		rows.Close()
	}
	restoredTotal:=int64(0)
	for _,t:=range targets {
		need:=t.quantity
		if movementType=="void" {
			need=t.quantity
		}
		rows,err:=q.Query(`SELECT a.id,a.batch_id,a.quantity_allocated-a.quantity_restored
			FROM sale_batch_allocations a JOIN stock_batches b ON b.id=a.batch_id AND b.tenant_id=a.tenant_id
			WHERE a.tenant_id=? AND a.sale_item_id=? AND b.branch_id=? AND b.product_id=?
			AND a.quantity_allocated>a.quantity_restored ORDER BY b.expiry_date,b.received_at,b.id`,
			tenant,t.saleItemID,branch,product)
		if err!=nil{return restoredTotal,err}
		type allocation struct{id,batch,available int64}
		allocs:=make([]allocation,0)
		for rows.Next(){var a allocation;if err:=rows.Scan(&a.id,&a.batch,&a.available);err!=nil{rows.Close();return restoredTotal,err};allocs=append(allocs,a)}
		if err:=rows.Err();err!=nil{rows.Close();return restoredTotal,err};rows.Close()
		for _,a:=range allocs {
			if need==0{break}
			take:=a.available;if take>need{take=need}
			if _,err:=q.Exec(`UPDATE stock_batches SET quantity_remaining=quantity_remaining+? WHERE tenant_id=? AND id=?`,take,tenant,a.batch);err!=nil{return restoredTotal,err}
			if _,err:=q.Exec(`UPDATE sale_batch_allocations SET quantity_restored=quantity_restored+? WHERE tenant_id=? AND id=? AND quantity_allocated-quantity_restored>=?`,take,tenant,a.id,take);err!=nil{return restoredTotal,err}
			need-=take;restoredTotal+=take
		}
	}
	return restoredTotal,nil
}

func recordTransferBatchDispatch(q dbtx, tenant, transferID, batchID, quantity int64) error {
	_,err:=q.Exec(`INSERT INTO transfer_batch_allocations
		(tenant_id,transfer_id,source_batch_id,quantity_dispatched,quantity_received)
		VALUES(?,?,?,?,0)
		ON CONFLICT(tenant_id,transfer_id,source_batch_id) DO UPDATE
		SET quantity_dispatched=transfer_batch_allocations.quantity_dispatched+EXCLUDED.quantity_dispatched`,
		tenant,transferID,batchID,quantity)
	return err
}

func receiveTransferBatchAllocations(q dbtx, tenant, transferID, toBranch, product, quantity int64, reference string) (int64,error) {
	rows,err:=q.Query(`SELECT a.id,a.source_batch_id,a.destination_batch_id,a.quantity_dispatched-a.quantity_received,
		b.batch_number,CAST(b.expiry_date AS TEXT),b.supplier_id
		FROM transfer_batch_allocations a JOIN stock_batches b ON b.id=a.source_batch_id AND b.tenant_id=a.tenant_id
		WHERE a.tenant_id=? AND a.transfer_id=? AND a.quantity_dispatched>a.quantity_received
		ORDER BY CASE WHEN b.expiry_date IS NULL THEN 1 ELSE 0 END,b.expiry_date,b.received_at,b.id`,
		tenant,transferID)
	if err!=nil{return 0,err}
	type allocation struct{id,source,available int64;dest sql.NullInt64;number string;expiry sql.NullString;supplier sql.NullInt64}
	allocs:=make([]allocation,0)
	for rows.Next(){var a allocation;if err:=rows.Scan(&a.id,&a.source,&a.dest,&a.available,&a.number,&a.expiry,&a.supplier);err!=nil{rows.Close();return 0,err};allocs=append(allocs,a)}
	if err:=rows.Err();err!=nil{rows.Close();return 0,err};rows.Close()
	remaining:=quantity
	for _,a:=range allocs {
		if remaining==0{break}
		take:=a.available;if take>remaining{take=remaining}
		now:=ts(time.Now())
		var destID int64
		if !a.dest.Valid {
			var existingExpiry sql.NullString
			lookupErr:=q.QueryRow(`SELECT id,CAST(expiry_date AS TEXT) FROM stock_batches
				WHERE tenant_id=? AND branch_id=? AND product_id=? AND batch_number=?`,tenant,toBranch,product,a.number).Scan(&destID,&existingExpiry)
			if lookupErr!=nil && lookupErr!=sql.ErrNoRows{return quantity-remaining,lookupErr}
			if lookupErr==nil {
				if existingExpiry.Valid!=a.expiry.Valid || (existingExpiry.Valid && existingExpiry.String!=a.expiry.String) {
					return quantity-remaining,batchLineageConflict("destination already has this batch number with a different expiry date")
				}
				if _,err=q.Exec(`UPDATE stock_batches SET quantity_received=quantity_received+?,quantity_remaining=quantity_remaining+?
					WHERE tenant_id=? AND id=?`,take,take,tenant,destID);err!=nil{return quantity-remaining,err}
			} else {
				var expiry any
				if a.expiry.Valid { expiry=a.expiry.String }
				var supplier any
				if a.supplier.Valid { supplier=a.supplier.Int64 }
				destID,err=insertID(q,databaseDialect(q),`INSERT INTO stock_batches
					(tenant_id,branch_id,product_id,supplier_id,batch_number,quantity_received,quantity_remaining,received_at,expiry_date,notes,created_at)
					VALUES(?,?,?,?,?,?,?,?,?,?,?)`,tenant,toBranch,product,supplier,a.number,take,take,now,expiry,"Transferred from "+reference,now)
				if err!=nil{return quantity-remaining,err}
			}
		} else {
			destID=a.dest.Int64
			if _,err=q.Exec(`UPDATE stock_batches SET quantity_received=quantity_received+?,quantity_remaining=quantity_remaining+?
				WHERE tenant_id=? AND id=?`,take,take,tenant,destID);err!=nil{return quantity-remaining,err}
		}
		if _,err=q.Exec(`UPDATE transfer_batch_allocations SET destination_batch_id=?,quantity_received=quantity_received+?
			WHERE tenant_id=? AND id=? AND quantity_dispatched-quantity_received>=?`,destID,take,tenant,a.id,take);err!=nil{return quantity-remaining,err}
		remaining-=take
	}
	return quantity-remaining,nil
}

func recordTransferBatchAllocations(q dbtx, tenant, branch, product, quantity int64, reference string) (int64,error) {
	transferID,ok,err:=transferIDFromReference(q,tenant,reference)
	if err!=nil||!ok{return 0,err}
	lots,err:=loadBatchLineageLots(q,tenant,branch,product,false);if err!=nil{return 0,err}
	remaining:=quantity
	for _,lot:=range lots {
		if remaining==0{break}
		take:=lot.Remaining;if take>remaining{take=remaining}
		if err:=recordTransferBatchDispatch(q,tenant,transferID,lot.ID,take);err!=nil{return quantity-remaining,err}
		remaining-=take
	}
	return quantity-remaining,nil
}

func restoreBatchStock(q dbtx, tenant, branch, product, quantity int64, movementType, reference string, note *string) error {
	restored,err:=restoreSaleBatchAllocations(q,tenant,branch,product,quantity,movementType,reference)
	if err!=nil{return err}
	remaining:=quantity-restored
	if remaining<=0{return nil}
	message:=fmt.Sprintf("Untracked legacy units restored by %s %s",movementType,reference)
	if note!=nil&&strings.TrimSpace(*note)!=""{message+=": "+strings.TrimSpace(*note)}
	now:=ts(time.Now())
	batchNo:=fmt.Sprintf("AUTO-%d",time.Now().UnixNano())
	_,err=q.Exec(`INSERT INTO stock_batches(tenant_id,branch_id,product_id,batch_number,quantity_received,quantity_remaining,received_at,notes,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`,tenant,branch,product,batchNo,remaining,remaining,now,message,now)
	return err
}

func batchLineageConflict(message string) error {
	return errf(http.StatusConflict,"%s",message)
}
