package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"time"
)

type stockTransferInput struct {
	FromBranchID int64 `json:"from_branch_id"`
	ToBranchID int64 `json:"to_branch_id"`
	ProductID int64 `json:"product_id"`
	Quantity int64 `json:"quantity"`
	Notes string `json:"notes"`
}

type StockTransfer struct {
	ID                 int64   `json:"id"`
	TransferNumber     string  `json:"transfer_number"`
	FromBranchID       int64   `json:"from_branch_id"`
	FromBranchName     string  `json:"from_branch_name"`
	ToBranchID         int64   `json:"to_branch_id"`
	ToBranchName       string  `json:"to_branch_name"`
	ProductID          int64   `json:"product_id"`
	ProductName        string  `json:"product_name"`
	SKU                string  `json:"sku"`
	QuantityRequested  int64   `json:"quantity_requested"`
	QuantityDispatched int64   `json:"quantity_dispatched"`
	QuantityReceived   int64   `json:"quantity_received"`
	Status             string  `json:"status"`
	Notes              *string `json:"notes"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
	ApprovedAt         *string `json:"approved_at"`
	DispatchedAt       *string `json:"dispatched_at"`
	CompletedAt        *string `json:"completed_at"`
}

const transferSelect = `SELECT t.id,t.transfer_number,t.from_branch_id,fb.name,t.to_branch_id,tb.name,
 t.product_id,p.name,p.sku,t.quantity_requested,t.quantity_dispatched,t.quantity_received,
 t.status,t.notes,t.created_at,t.updated_at,t.approved_at,t.dispatched_at,t.completed_at
 FROM stock_transfers t
 JOIN branches fb ON fb.id=t.from_branch_id AND fb.tenant_id=t.tenant_id
 JOIN branches tb ON tb.id=t.to_branch_id AND tb.tenant_id=t.tenant_id
 JOIN products p ON p.id=t.product_id AND p.tenant_id=t.tenant_id`

func scanStockTransfer(row scanner) (StockTransfer, error) {
	var t StockTransfer
	err := row.Scan(&t.ID,&t.TransferNumber,&t.FromBranchID,&t.FromBranchName,&t.ToBranchID,&t.ToBranchName,
		&t.ProductID,&t.ProductName,&t.SKU,&t.QuantityRequested,&t.QuantityDispatched,&t.QuantityReceived,
		&t.Status,&t.Notes,&t.CreatedAt,&t.UpdatedAt,&t.ApprovedAt,&t.DispatchedAt,&t.CompletedAt)
	return t,err
}

func (s *Server) listStockTransfers(w http.ResponseWriter,r *http.Request) error {
	p:=newParams(r)
	status:=p.str("status")
	limit,offset:=p.page(100,500)
	if status!="" { switch status {case "requested","approved","in_transit","partially_received","received","rejected","cancelled": default:p.fail("invalid transfer status")} }
	if p.err!=nil{return p.err}
	query:=transferSelect+" WHERE t.tenant_id=?"
	args:=[]any{tenantIDFromRequest(r)}
	if status!="" {query+=" AND t.status=?";args=append(args,status)}
	query+=" ORDER BY t.id DESC LIMIT ? OFFSET ?"
	args=append(args,limit,offset)
	rows,err:=s.db.Query(query,args...);if err!=nil{return err}
	defer rows.Close()
	out:=make([]StockTransfer,0)
	for rows.Next(){item,e:=scanStockTransfer(rows);if e!=nil{return e};out=append(out,item)}
	if err=rows.Err();err!=nil{return err}
	return writeJSON(w,http.StatusOK,out)
}

func (s *Server) createStockTransfer(w http.ResponseWriter,r *http.Request) error {
	var in stockTransferInput
	if err:=decode(w,r,&in);err!=nil{return err}
	if in.Quantity<=0{return errf(422,"quantity must be greater than zero")}
	if in.FromBranchID==in.ToBranchID{return errf(422,"source and destination branches must differ")}
	tenant:=tenantIDFromRequest(r);now:=ts(time.Now());number:=fmt.Sprintf("TR-%d",time.Now().UnixNano())
	var id int64
	err:=withTx(s.db,func(tx dbtx)error{
		if _,err:=activeBranch(tx,in.FromBranchID,tenant);err!=nil{return err}
		if _,err:=activeBranch(tx,in.ToBranchID,tenant);err!=nil{return err}
		if _,err:=activeProduct(tx,in.ProductID,tenant);err!=nil{return err}
		var available int64
		stockErr:=tx.QueryRow(`SELECT quantity FROM stock WHERE tenant_id=? AND branch_id=? AND product_id=?`,tenant,in.FromBranchID,in.ProductID).Scan(&available)
		if stockErr!=nil && stockErr!=sql.ErrNoRows{return stockErr}
		if in.Quantity>available{return errf(409,"requested quantity exceeds the source branch's available stock (%d)",available)}
		return insertErrTransfer(tx,s.db.dialect,tenant,number,in,now,&id)
	})
	if err!=nil{return err}
	item,err:=s.getStockTransfer(tenant,id);if err!=nil{return err}
	return writeJSON(w,http.StatusCreated,item)
}

func insertErrTransfer(tx dbtx,dialect string,tenant int64,number string,in stockTransferInput,now string,id *int64) error {
	var err error
	*id,err=insertID(tx,dialect,`INSERT INTO stock_transfers(tenant_id,transfer_number,from_branch_id,to_branch_id,product_id,quantity_requested,status,notes,created_at,updated_at)
	 VALUES(?,?,?,?,?,?,'requested',?,?,?)`,tenant,number,in.FromBranchID,in.ToBranchID,in.ProductID,in.Quantity,nz(in.Notes),now,now)
	return err
}

func (s *Server) getStockTransfer(tenant,id int64)(StockTransfer,error){
	return scanStockTransfer(s.db.QueryRow(transferSelect+" WHERE t.tenant_id=? AND t.id=?",tenant,id))
}

func (s *Server) getStockTransferH(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil { return err }
	item, err := s.getStockTransfer(tenantIDFromRequest(r), id)
	if err == sql.ErrNoRows { return errf(http.StatusNotFound, "stock transfer not found") }
	if err != nil { return err }
	return writeJSON(w, http.StatusOK, item)
}

func (s *Server) updateStockTransferStatus(w http.ResponseWriter,r *http.Request,action string) error {
	id,err:=pathID(r);if err!=nil{return err}
	tenant:=tenantIDFromRequest(r);now:=ts(time.Now())
	err=withTx(s.db,func(tx dbtx)error{
		var status string
		if err:=tx.QueryRow(`SELECT status FROM stock_transfers WHERE id=? AND tenant_id=?`,id,tenant).Scan(&status);err!=nil{if err==sql.ErrNoRows{return errf(404,"stock transfer not found")};return err}
		var result sql.Result
		switch action {
		case "approve","reject","cancel":
			if status!="requested"{return errf(409,"only requested transfers can be %s",map[string]string{"approve":"approved","reject":"rejected","cancel":"cancelled"}[action])}
			next:=map[string]string{"approve":"approved","reject":"rejected","cancel":"cancelled"}[action]
			if action=="approve"{result,err=tx.Exec(`UPDATE stock_transfers SET status=?,approved_at=?,updated_at=? WHERE id=? AND tenant_id=? AND status='requested'`,next,now,now,id,tenant)}else{result,err=tx.Exec(`UPDATE stock_transfers SET status=?,updated_at=? WHERE id=? AND tenant_id=? AND status='requested'`,next,now,id,tenant)}
		case "dispatch":
			if status!="approved"{return errf(409,"only approved transfers can be dispatched")}
			var from,product,qty int64;var number string;var note *string
			if err=tx.QueryRow(`SELECT from_branch_id,product_id,quantity_requested,transfer_number,notes FROM stock_transfers WHERE id=? AND tenant_id=?`,id,tenant).Scan(&from,&product,&qty,&number,&note);err!=nil{return err}
			if _,err=changeStock(tx,tenant,from,product,-qty,"transfer_out",number,note);err!=nil{return err}
			result,err=tx.Exec(`UPDATE stock_transfers SET status='in_transit',quantity_dispatched=?,dispatched_at=?,updated_at=? WHERE id=? AND tenant_id=? AND status='approved'`,qty,now,now,id,tenant)
		default:return errf(400,"unsupported transfer action")
		}
		if err!=nil{return err};n,_:=result.RowsAffected();if n==0{return errf(409,"transfer status changed; refresh and try again")};return nil
	})
	if err!=nil{return err}
	item,err:=s.getStockTransfer(tenant,id);if err!=nil{return err}
	return writeJSON(w,http.StatusOK,item)
}

func (s *Server) receiveStockTransfer(w http.ResponseWriter,r *http.Request) error {
	id,err:=pathID(r);if err!=nil{return err}
	var in struct{Quantity int64 `json:"quantity"`;Notes string `json:"notes"`}
	if err=decode(w,r,&in);err!=nil{return err}
	if in.Quantity<=0{return errf(422,"received quantity must be greater than zero")}
	tenant:=tenantIDFromRequest(r);now:=ts(time.Now())
	err=withTx(s.db,func(tx dbtx)error{
		var status,number string;var to,product,dispatched,received int64;var note *string
		if err:=tx.QueryRow(`SELECT status,transfer_number,to_branch_id,product_id,quantity_dispatched,quantity_received,notes FROM stock_transfers WHERE id=? AND tenant_id=?`,id,tenant).Scan(&status,&number,&to,&product,&dispatched,&received,&note);err!=nil{if err==sql.ErrNoRows{return errf(404,"stock transfer not found")};return err}
		if status!="in_transit"&&status!="partially_received"{return errf(409,"only dispatched transfers can be received")}
		if in.Quantity>dispatched-received{return errf(422,"received quantity exceeds the outstanding dispatched quantity")}
		ref:=number
		if in.Notes!="" {note=&in.Notes}
		if _,err:=changeStock(tx,tenant,to,product,in.Quantity,"transfer_in",ref,note);err!=nil{return err}
		total:=received+in.Quantity;next:="partially_received";var completed any
		if total==dispatched{next="received";completed=now}
		res,err:=tx.Exec(`UPDATE stock_transfers SET quantity_received=?,status=?,completed_at=?,updated_at=? WHERE id=? AND tenant_id=? AND status IN ('in_transit','partially_received') AND quantity_received=?`,total,next,completed,now,id,tenant,received)
		if err!=nil{return err};n,_:=res.RowsAffected();if n==0{return errf(409,"transfer changed while receiving; refresh and try again")}
		return nil
	})
	if err!=nil{return err}
	item,err:=s.getStockTransfer(tenant,id);if err!=nil{return err}
	return writeJSON(w,http.StatusOK,item)
}
