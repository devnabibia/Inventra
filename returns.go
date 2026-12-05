package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type SaleReturnItem struct {
	ID int64 `json:"id"`
	SaleItemID int64 `json:"sale_item_id"`
	ProductID int64 `json:"product_id"`
	ProductName string `json:"product_name"`
	SKU string `json:"sku"`
	Quantity int64 `json:"quantity"`
	UnitPrice float64 `json:"unit_price"`
	UnitCost float64 `json:"unit_cost"`
}
type SaleReturn struct {
	ID int64 `json:"id"`
	SaleID int64 `json:"sale_id"`
	BranchID int64 `json:"branch_id"`
	ReturnNumber string `json:"return_number"`
	Reason string `json:"reason"`
	RefundMethod string `json:"refund_method"`
	RefundAmount float64 `json:"refund_amount"`
	Restocked bool `json:"restocked"`
	CreatedAt string `json:"created_at"`
	Items []SaleReturnItem `json:"items"`
}
func loadSaleReturn(q dbtx,id,tenant int64)(*SaleReturn,error){
	var v SaleReturn;var cents int64
	e:=q.QueryRow(`SELECT id,sale_id,branch_id,return_number,reason,refund_method,refund_cents,restock,created_at FROM sale_returns WHERE id=? AND tenant_id=?`,id,tenant).Scan(&v.ID,&v.SaleID,&v.BranchID,&v.ReturnNumber,&v.Reason,&v.RefundMethod,&cents,&v.Restocked,&v.CreatedAt)
	if errors.Is(e,sql.ErrNoRows){return nil,errf(404,"sale return not found")};if e!=nil{return nil,e};v.RefundAmount=money(cents);v.Items=[]SaleReturnItem{}
	rows,e:=q.Query(`SELECT ri.id,ri.sale_item_id,ri.product_id,p.name,p.sku,ri.quantity,ri.unit_price_cents,ri.unit_cost_cents FROM sale_return_items ri JOIN products p ON p.id=ri.product_id AND p.tenant_id=ri.tenant_id WHERE ri.tenant_id=? AND ri.return_id=? ORDER BY ri.id`,tenant,id);if e!=nil{return nil,e};defer rows.Close()
	for rows.Next(){var it SaleReturnItem;var price,cost int64;if e=rows.Scan(&it.ID,&it.SaleItemID,&it.ProductID,&it.ProductName,&it.SKU,&it.Quantity,&price,&cost);e!=nil{return nil,e};it.UnitPrice=money(price);it.UnitCost=money(cost);v.Items=append(v.Items,it)}
	return &v,rows.Err()
}
func listSaleReturns(q dbtx,tenant,saleID int64)([]*SaleReturn,error){
	ids,e:=queryAll(q,func(rows *sql.Rows)(int64,error){var id int64;err:=rows.Scan(&id);return id,err},`SELECT id FROM sale_returns WHERE tenant_id=? AND sale_id=? ORDER BY id DESC`,tenant,saleID);if e!=nil{return nil,e}
	out:=make([]*SaleReturn,0,len(ids));for _,id:=range ids{v,err:=loadSaleReturn(q,id,tenant);if err!=nil{return nil,err};out=append(out,v)};return out,nil
}
func lockSaleForUpdate(tx dbtx,dialect string,saleID,tenant int64)error{
	clause:="";if dialect=="postgres"{clause=" FOR UPDATE"}
	var found int64
	err:=tx.QueryRow(`SELECT id FROM sales WHERE id=? AND tenant_id=?`+clause,saleID,tenant).Scan(&found)
	if errors.Is(err,sql.ErrNoRows){return errf(404,"sale not found")};return err
}
func (s *Server) createSaleReturn(w http.ResponseWriter,r *http.Request)error{
	saleID,e:=pathID(r);if e!=nil{return e}
	var in struct{Reason string `json:"reason"`;RefundMethod string `json:"refund_method"`;Restock *bool `json:"restock"`;Items []struct{SaleItemID int64 `json:"sale_item_id"`;Quantity int64 `json:"quantity"`} `json:"items"`}
	if e=decode(w,r,&in);e!=nil{return e};in.Reason=strings.TrimSpace(in.Reason);in.RefundMethod=strings.ToLower(strings.TrimSpace(in.RefundMethod))
	if in.Reason==""||len(in.Reason)>500{return errf(422,"return reason is required (max 500 characters)")};if in.RefundMethod!="cash"&&in.RefundMethod!="mpesa"&&in.RefundMethod!="card"{return errf(422,"refund_method must be cash, mpesa or card")};if len(in.Items)==0||len(in.Items)>100{return errf(422,"1 to 100 returned sale lines are required")}
	restock:=true;if in.Restock!=nil{restock=*in.Restock};tenant:=tenantIDFromRequest(r);var returnID int64
	e=withTx(s.db,func(tx dbtx)error{
		if err:=lockSaleForUpdate(tx,databaseDialect(tx),saleID,tenant);err!=nil{return err}
		sale,err:=getSale(tx,saleID,tenant);if err!=nil{return err};if sale.Status!="completed"{return errf(409,"only completed sales can be returned")}
		sold:=make(map[int64]SaleItem,len(sale.Items));for _,item:=range sale.Items{sold[item.ID]=item}
		seen:=map[int64]bool{};type pending struct{item SaleItem;quantity int64};lines:=make([]pending,0,len(in.Items));var total int64
		for _,line:=range in.Items{
			if line.SaleItemID<1||line.Quantity<1||line.Quantity>10000000{return errf(422,"sale_item_id and positive quantity are required")}
			if seen[line.SaleItemID]{return errf(422,"a sale line may only appear once per return")};seen[line.SaleItemID]=true
			item,ok:=sold[line.SaleItemID];if !ok{return errf(404,"sale item does not belong to this sale")}
			var returned int64
			if err=tx.QueryRow(`SELECT COALESCE(SUM(ri.quantity),0) FROM sale_return_items ri JOIN sale_returns sr ON sr.id=ri.return_id AND sr.tenant_id=ri.tenant_id WHERE sr.tenant_id=? AND sr.sale_id=? AND ri.sale_item_id=?`,tenant,saleID,line.SaleItemID).Scan(&returned);err!=nil{return err}
			if line.Quantity>item.Quantity-returned{return errf(409,"return quantity exceeds the unreturned sold quantity")}
			price:=toCents(item.UnitPrice);if price>0&&line.Quantity>(1<<62)/price{return errf(422,"refund total is too large")};total+=price*line.Quantity
			lines=append(lines,pending{item,line.Quantity})
		}
		now:=ts(time.Now());number:=fmt.Sprintf("RET-%s-%d",time.Now().UTC().Format("20060102"),time.Now().UnixNano())
		returnID,err=insertID(tx,databaseDialect(tx),`INSERT INTO sale_returns(tenant_id,sale_id,branch_id,return_number,reason,refund_method,refund_cents,restock,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,tenant,saleID,sale.BranchID,number,in.Reason,in.RefundMethod,total,boolInt(restock),now);if err!=nil{return err}
		for _,line:=range lines{
			price,cost:=toCents(line.item.UnitPrice),toCents(line.item.UnitCost)
			if _,err=tx.Exec(`INSERT INTO sale_return_items(tenant_id,return_id,sale_item_id,product_id,quantity,unit_price_cents,unit_cost_cents) VALUES(?,?,?,?,?,?,?)`,tenant,returnID,line.item.ID,line.item.ProductID,line.quantity,price,cost);err!=nil{return err}
			if restock{note:="Customer return: "+in.Reason;if _,err=changeStock(tx,tenant,sale.BranchID,line.item.ProductID,line.quantity,"sale_return",number,&note);err!=nil{return err}}
		}
		return nil
	})
	if e!=nil{return e};v,e:=loadSaleReturn(s.db,returnID,tenant);if e!=nil{return e};return writeJSON(w,201,v)
}
func (s *Server) getSaleReturns(w http.ResponseWriter,r *http.Request)error{
	saleID,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r);if _,e=getSale(s.db,saleID,tenant);e!=nil{return e}
	out,e:=listSaleReturns(s.db,tenant,saleID);if e!=nil{return e};return writeJSON(w,200,out)
}
