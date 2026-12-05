package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"
)

type StocktakeItem struct {
	ID int64 `json:"id"`
	ProductID int64 `json:"product_id"`
	ProductName string `json:"product_name"`
	SKU string `json:"sku"`
	ExpectedQuantity int64 `json:"expected_quantity"`
	CountedQuantity int64 `json:"counted_quantity"`
	Variance int64 `json:"variance"`
}
type Stocktake struct {
	ID int64 `json:"id"`
	CountNumber string `json:"count_number"`
	BranchID int64 `json:"branch_id"`
	BranchName string `json:"branch_name"`
	Status string `json:"status"`
	Notes *string `json:"notes"`
	CreatedAt string `json:"created_at"`
	AppliedAt *string `json:"applied_at"`
	Items []StocktakeItem `json:"items"`
}
func loadStocktake(q dbtx,id,tenant int64)(*Stocktake,error){
	var v Stocktake
	e:=q.QueryRow(`SELECT st.id,st.count_number,st.branch_id,b.name,st.status,st.notes,st.created_at,st.applied_at FROM stocktakes st JOIN branches b ON b.id=st.branch_id AND b.tenant_id=st.tenant_id WHERE st.id=? AND st.tenant_id=?`,id,tenant).Scan(&v.ID,&v.CountNumber,&v.BranchID,&v.BranchName,&v.Status,&v.Notes,&v.CreatedAt,&v.AppliedAt)
	if errors.Is(e,sql.ErrNoRows){return nil,errf(404,"stocktake not found")};if e!=nil{return nil,e}
	v.Items=[]StocktakeItem{}
	rows,e:=q.Query(`SELECT si.id,si.product_id,p.name,p.sku,si.expected_quantity,si.counted_quantity FROM stocktake_items si JOIN products p ON p.id=si.product_id AND p.tenant_id=si.tenant_id WHERE si.tenant_id=? AND si.stocktake_id=? ORDER BY p.name`,tenant,id);if e!=nil{return nil,e};defer rows.Close()
	for rows.Next(){var it StocktakeItem;if e=rows.Scan(&it.ID,&it.ProductID,&it.ProductName,&it.SKU,&it.ExpectedQuantity,&it.CountedQuantity);e!=nil{return nil,e};it.Variance=it.CountedQuantity-it.ExpectedQuantity;v.Items=append(v.Items,it)}
	return &v,rows.Err()
}
func (s *Server) createStocktake(w http.ResponseWriter,r *http.Request) error {
	var in struct{BranchID int64 `json:"branch_id"`;Notes *string `json:"notes"`;Items []struct{ProductID int64 `json:"product_id"`;CountedQuantity int64 `json:"counted_quantity"`} `json:"items"`}
	if e:=decode(w,r,&in);e!=nil{return e};if in.BranchID<1||len(in.Items)==0||len(in.Items)>2000{return errf(422,"branch_id and 1 to 2000 counted products are required")}
	tenant:=tenantIDFromRequest(r);var id int64
	e:=withTx(s.db,func(tx dbtx)error{
		if _,err:=activeBranch(tx,in.BranchID,tenant);err!=nil{return err}
		now:=ts(time.Now());number:=fmt.Sprintf("ST-%s-%d",time.Now().UTC().Format("20060102"),time.Now().UnixNano())
		var err error
		id,err=insertID(tx,databaseDialect(tx),`INSERT INTO stocktakes(tenant_id,branch_id,count_number,status,notes,created_at) VALUES(?,?,?,'draft',?,?)`,tenant,in.BranchID,number,in.Notes,now);if err!=nil{return err}
		seen:=map[int64]bool{}
		for _,line:=range in.Items{
			if line.ProductID<1||line.CountedQuantity<0||line.CountedQuantity>10000000{return errf(422,"product_id must be valid and counted_quantity between 0 and 10000000")}
			if seen[line.ProductID]{return errf(422,"each product may only appear once in a stocktake")};seen[line.ProductID]=true
			if _,err=activeProduct(tx,line.ProductID,tenant);err!=nil{return err}
			var expected int64
			err=tx.QueryRow(`SELECT quantity FROM stock WHERE tenant_id=? AND branch_id=? AND product_id=?`,tenant,in.BranchID,line.ProductID).Scan(&expected)
			if err!=nil&&!errors.Is(err,sql.ErrNoRows){return err};if errors.Is(err,sql.ErrNoRows){expected=0}
			if _,err=tx.Exec(`INSERT INTO stocktake_items(tenant_id,stocktake_id,product_id,expected_quantity,counted_quantity) VALUES(?,?,?,?,?)`,tenant,id,line.ProductID,expected,line.CountedQuantity);err!=nil{return err}
		}
		return nil
	})
	if e!=nil{return e};v,e:=loadStocktake(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,201,v)
}
func (s *Server) listStocktakes(w http.ResponseWriter,r *http.Request) error {
	p:=newParams(r);status:=p.str("status");limit,offset:=p.page(50,200);if p.err!=nil{return p.err}
	switch status{case "","draft","applied","cancelled":default:return errf(400,"invalid stocktake status")}
	wh:=where{};wh.add("tenant_id=?",tenantIDFromRequest(r));if status!=""{wh.add("status=?",status)}
	ids,e:=queryAll(s.db,func(rows *sql.Rows)(int64,error){var id int64;err:=rows.Scan(&id);return id,err},`SELECT id FROM stocktakes`+wh.sql()+` ORDER BY id DESC LIMIT ? OFFSET ?`,append(wh.args,limit,offset)...);if e!=nil{return e}
	out:=make([]*Stocktake,0,len(ids));for _,id:=range ids{v,err:=loadStocktake(s.db,id,tenantIDFromRequest(r));if err!=nil{return err};out=append(out,v)};return writeJSON(w,200,out)
}
func (s *Server) getStocktake(w http.ResponseWriter,r *http.Request) error {id,e:=pathID(r);if e!=nil{return e};v,e:=loadStocktake(s.db,id,tenantIDFromRequest(r));if e!=nil{return e};return writeJSON(w,200,v)}
func (s *Server) applyStocktake(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	e=withTx(s.db,func(tx dbtx)error{
		// Claim the draft in the same transaction. Concurrent apply requests cannot
		// both commit stock adjustments for the same count.
		res,err:=tx.Exec(`UPDATE stocktakes SET status='applied',applied_at=? WHERE id=? AND tenant_id=? AND status='draft'`,ts(time.Now()),id,tenant);if err!=nil{return err};n,_:=res.RowsAffected()
		if n==0{var exists int;err=tx.QueryRow(`SELECT 1 FROM stocktakes WHERE id=? AND tenant_id=?`,id,tenant).Scan(&exists);if errors.Is(err,sql.ErrNoRows){return errf(404,"stocktake not found")};if err!=nil{return err};return errf(409,"only draft stocktakes can be applied")}
		var branch int64;var number string
		if err=tx.QueryRow(`SELECT branch_id,count_number FROM stocktakes WHERE id=? AND tenant_id=?`,id,tenant).Scan(&branch,&number);err!=nil{return err}
		rows,err:=tx.Query(`SELECT product_id,expected_quantity,counted_quantity FROM stocktake_items WHERE tenant_id=? AND stocktake_id=? ORDER BY id`,tenant,id);if err!=nil{return err}
		type countLine struct{product,counted int64};changes:=[]countLine{}
		for rows.Next(){var product,expected,counted int64;if err=rows.Scan(&product,&expected,&counted);err!=nil{rows.Close();return err};changes=append(changes,countLine{product,counted})}
		if err=rows.Err();err!=nil{rows.Close();return err};rows.Close()
		for _,line:=range changes{
			var current int64
			err=tx.QueryRow(`SELECT quantity FROM stock WHERE tenant_id=? AND branch_id=? AND product_id=?`,tenant,branch,line.product).Scan(&current)
			if err!=nil&&!errors.Is(err,sql.ErrNoRows){return err};if errors.Is(err,sql.ErrNoRows){current=0}
			delta:=line.counted-current
			if _,err=tx.Exec(`UPDATE stocktake_items SET expected_quantity=? WHERE tenant_id=? AND stocktake_id=? AND product_id=?`,current,tenant,id,line.product);err!=nil{return err}
			if delta!=0{note:="Physical stocktake variance";if _,err=changeStock(tx,tenant,branch,line.product,delta,"stocktake_adjust",number,&note);err!=nil{return err}}
		}
		return nil
	})
	if e!=nil{return e};v,e:=loadStocktake(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,v)
}
func (s *Server) cancelStocktake(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	res,e:=s.db.Exec(`UPDATE stocktakes SET status='cancelled' WHERE id=? AND tenant_id=? AND status='draft'`,id,tenant);if e!=nil{return e};n,_:=res.RowsAffected();if n==0{if _,err:=loadStocktake(s.db,id,tenant);err!=nil{return err};return errf(409,"only draft stocktakes can be cancelled")}
	v,e:=loadStocktake(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,v)
}
