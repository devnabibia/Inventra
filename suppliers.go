package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Supplier struct {
	ID int64 `json:"id"`
	Name string `json:"name"`
	ContactName *string `json:"contact_name"`
	Email *string `json:"email"`
	Phone *string `json:"phone"`
	Address *string `json:"address"`
	TaxNumber *string `json:"tax_number"`
	Notes *string `json:"notes"`
	IsActive bool `json:"is_active"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}
const supplierCols = `id,name,contact_name,email,phone,address,tax_number,notes,is_active,created_at,updated_at`
func scanSupplier(sc scanner) (*Supplier,error) { var v Supplier; err:=sc.Scan(&v.ID,&v.Name,&v.ContactName,&v.Email,&v.Phone,&v.Address,&v.TaxNumber,&v.Notes,&v.IsActive,&v.CreatedAt,&v.UpdatedAt); return &v,err }
func getSupplier(q dbtx,id,tenant int64)(*Supplier,error) { v,e:=scanSupplier(q.QueryRow(`SELECT `+supplierCols+` FROM suppliers WHERE id=? AND tenant_id=?`,id,tenant)); if errors.Is(e,sql.ErrNoRows){return nil,errf(http.StatusNotFound,"supplier not found")}; return v,e }

func (s *Server) createSupplier(w http.ResponseWriter,r *http.Request) error {
	var in struct { Name string `json:"name"`; ContactName *string `json:"contact_name"`; Email *string `json:"email"`; Phone *string `json:"phone"`; Address *string `json:"address"`; TaxNumber *string `json:"tax_number"`; Notes *string `json:"notes"` }
	if e:=decode(w,r,&in);e!=nil{return e}; in.Name=strings.TrimSpace(in.Name)
	if in.Name==""||len(in.Name)>120{return errf(422,"supplier name is required (max 120 characters)")}
	now:=ts(time.Now()); tenant:=tenantIDFromRequest(r)
	id,e:=insertID(s.db,s.db.dialect,`INSERT INTO suppliers(tenant_id,name,contact_name,email,phone,address,tax_number,notes,is_active,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,1,?,?)`,tenant,in.Name,in.ContactName,in.Email,in.Phone,in.Address,in.TaxNumber,in.Notes,now,now)
	if e!=nil{return e}; v,e:=getSupplier(s.db,id,tenant); if e!=nil{return e}; return writeJSON(w,201,v)
}
func (s *Server) listSuppliers(w http.ResponseWriter,r *http.Request) error {
	p:=newParams(r); q:=p.str("q"); active:=p.boolean("active_only",true); limit,offset:=p.page(50,500); if p.err!=nil{return p.err}
	wh:=where{}; wh.add("tenant_id=?",tenantIDFromRequest(r)); if q!=""{like:="%"+escapeLike(q)+"%";wh.add("(name LIKE ? OR phone LIKE ? OR email LIKE ?)",like,like,like)}; if active{wh.add("is_active=1")}
	rows,e:=queryAll(s.db,func(rows *sql.Rows)(*Supplier,error){return scanSupplier(rows)},`SELECT `+supplierCols+` FROM suppliers`+wh.sql()+` ORDER BY name LIMIT ? OFFSET ?`,append(wh.args,limit,offset)...)
	if e!=nil{return e}; return writeJSON(w,200,rows)
}
func (s *Server) updateSupplier(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	var in struct { Name *string `json:"name"`; ContactName *string `json:"contact_name"`; Email *string `json:"email"`; Phone *string `json:"phone"`; Address *string `json:"address"`; TaxNumber *string `json:"tax_number"`; Notes *string `json:"notes"`; IsActive *bool `json:"is_active"` }
	if e=decode(w,r,&in);e!=nil{return e};if _,e=getSupplier(s.db,id,tenant);e!=nil{return e}
	var set setter
	if in.Name!=nil {v:=strings.TrimSpace(*in.Name);if v==""||len(v)>120{return errf(422,"supplier name is required (max 120 characters)")};set.add("name",v)}
	if in.ContactName!=nil{set.add("contact_name",in.ContactName)};if in.Email!=nil{set.add("email",in.Email)};if in.Phone!=nil{set.add("phone",in.Phone)};if in.Address!=nil{set.add("address",in.Address)};if in.TaxNumber!=nil{set.add("tax_number",in.TaxNumber)};if in.Notes!=nil{set.add("notes",in.Notes)};if in.IsActive!=nil{set.add("is_active",boolInt(*in.IsActive))}
	set.add("updated_at",ts(time.Now()));if e=set.apply(s.db,"suppliers",id,tenant);e!=nil{return e};v,e:=getSupplier(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,v)
}

type PurchaseOrderItem struct {
	ID int64 `json:"id"`
	ProductID int64 `json:"product_id"`
	ProductName string `json:"product_name"`
	SKU string `json:"sku"`
	QuantityOrdered int64 `json:"quantity_ordered"`
	QuantityReceived int64 `json:"quantity_received"`
	UnitCost float64 `json:"unit_cost"`
}
type PurchaseOrder struct {
	ID int64 `json:"id"`
	SupplierID int64 `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	BranchID int64 `json:"branch_id"`
	BranchName string `json:"branch_name"`
	OrderNumber string `json:"order_number"`
	Status string `json:"status"`
	Notes *string `json:"notes"`
	Subtotal float64 `json:"subtotal"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Items []PurchaseOrderItem `json:"items"`
}
func loadPurchaseOrder(q dbtx,id,tenant int64)(*PurchaseOrder,error) {
	var o PurchaseOrder;var cents int64
	e:=q.QueryRow(`SELECT po.id,po.supplier_id,s.name,po.branch_id,b.name,po.order_number,po.status,po.notes,po.subtotal_cents,po.created_at,po.updated_at FROM purchase_orders po JOIN suppliers s ON s.id=po.supplier_id AND s.tenant_id=po.tenant_id JOIN branches b ON b.id=po.branch_id AND b.tenant_id=po.tenant_id WHERE po.id=? AND po.tenant_id=?`,id,tenant).Scan(&o.ID,&o.SupplierID,&o.SupplierName,&o.BranchID,&o.BranchName,&o.OrderNumber,&o.Status,&o.Notes,&cents,&o.CreatedAt,&o.UpdatedAt)
	if errors.Is(e,sql.ErrNoRows){return nil,errf(404,"purchase order not found")};if e!=nil{return nil,e};o.Subtotal=money(cents);o.Items=[]PurchaseOrderItem{}
	rows,e:=q.Query(`SELECT i.id,i.product_id,p.name,p.sku,i.quantity_ordered,i.quantity_received,i.unit_cost_cents FROM purchase_order_items i JOIN products p ON p.id=i.product_id AND p.tenant_id=i.tenant_id WHERE i.tenant_id=? AND i.purchase_order_id=? ORDER BY i.id`,tenant,id);if e!=nil{return nil,e};defer rows.Close()
	for rows.Next(){var it PurchaseOrderItem;var cost int64;if e=rows.Scan(&it.ID,&it.ProductID,&it.ProductName,&it.SKU,&it.QuantityOrdered,&it.QuantityReceived,&cost);e!=nil{return nil,e};it.UnitCost=money(cost);o.Items=append(o.Items,it)}
	return &o,rows.Err()
}
func (s *Server) createPurchaseOrder(w http.ResponseWriter,r *http.Request) error {
	var in struct { SupplierID int64 `json:"supplier_id"`;BranchID int64 `json:"branch_id"`;Notes *string `json:"notes"`;Items []struct{ProductID int64 `json:"product_id"`;Quantity int64 `json:"quantity"`;UnitCost float64 `json:"unit_cost"`} `json:"items"` }
	if e:=decode(w,r,&in);e!=nil{return e};if in.SupplierID<1||in.BranchID<1||len(in.Items)==0||len(in.Items)>200{return errf(422,"supplier, branch and 1 to 200 order lines are required")}
	tenant:=tenantIDFromRequest(r);var id int64
	e:=withTx(s.db,func(tx dbtx)error{
		sup,err:=getSupplier(tx,in.SupplierID,tenant);if err!=nil{return err};if !sup.IsActive{return errf(409,"supplier is inactive")}
		if _,err=activeBranch(tx,in.BranchID,tenant);err!=nil{return err}
		now:=ts(time.Now());number:=fmt.Sprintf("PO-%s-%d",time.Now().UTC().Format("20060102"),time.Now().UnixNano())
		id,err=insertID(tx,databaseDialect(tx),`INSERT INTO purchase_orders(tenant_id,supplier_id,branch_id,order_number,status,notes,subtotal_cents,created_at,updated_at) VALUES(?,?,?,?,'draft',?,0,?,?)`,tenant,in.SupplierID,in.BranchID,number,in.Notes,now,now);if err!=nil{return err}
		var total int64
		for _,line:=range in.Items{
			if line.ProductID<1||line.Quantity<1||line.Quantity>10000000||!validMoney(line.UnitCost)||line.UnitCost>=1000000000{return errf(422,"each line needs a valid product, quantity (1–10000000), and non-negative unit cost")}
			if _,err=activeProduct(tx,line.ProductID,tenant);err!=nil{return err}
			cost:=toCents(line.UnitCost);if cost>0&&line.Quantity> (1<<62)/cost{return errf(422,"purchase order total is too large")}
			total+=cost*line.Quantity;if total<0{return errf(422,"purchase order total is too large")}
			if _,err=tx.Exec(`INSERT INTO purchase_order_items(tenant_id,purchase_order_id,product_id,quantity_ordered,quantity_received,unit_cost_cents) VALUES(?,?,?,?,0,?)`,tenant,id,line.ProductID,line.Quantity,cost);err!=nil{return err}
		}
		_,err=tx.Exec(`UPDATE purchase_orders SET subtotal_cents=?,updated_at=? WHERE id=? AND tenant_id=?`,total,now,id,tenant);return err
	})
	if e!=nil{return e};o,e:=loadPurchaseOrder(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,201,o)
}
func (s *Server) updatePurchaseOrder(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e}
	var in struct {
		SupplierID int64 `json:"supplier_id"`
		BranchID int64 `json:"branch_id"`
		Notes *string `json:"notes"`
		Items []struct {
			ProductID int64 `json:"product_id"`
			Quantity int64 `json:"quantity"`
			UnitCost float64 `json:"unit_cost"`
		} `json:"items"`
	}
	if e=decode(w,r,&in);e!=nil{return e}
	if in.SupplierID<1||in.BranchID<1||len(in.Items)==0||len(in.Items)>200{return errf(422,"supplier, branch and 1 to 200 order lines are required")}
	tenant:=tenantIDFromRequest(r)
	e=withTx(s.db,func(tx dbtx)error{
		var status string
		err:=tx.QueryRow(`SELECT status FROM purchase_orders WHERE id=? AND tenant_id=?`,id,tenant).Scan(&status)
		if errors.Is(err,sql.ErrNoRows){return errf(404,"purchase order not found")}
		if err!=nil{return err}
		if status!="draft"{return errf(409,"only draft purchase orders can be edited")}
		sup,err:=getSupplier(tx,in.SupplierID,tenant);if err!=nil{return err}
		if !sup.IsActive{return errf(409,"supplier is inactive")}
		if _,err=activeBranch(tx,in.BranchID,tenant);err!=nil{return err}
		var total int64
		for _,line:=range in.Items{
			if line.ProductID<1||line.Quantity<1||line.Quantity>10000000||!validMoney(line.UnitCost)||line.UnitCost>=1000000000{return errf(422,"each line needs a valid product, quantity (1–10000000), and non-negative unit cost")}
			if _,err=activeProduct(tx,line.ProductID,tenant);err!=nil{return err}
			cost:=toCents(line.UnitCost)
			if cost>0&&line.Quantity>(1<<62)/cost{return errf(422,"purchase order total is too large")}
			total+=cost*line.Quantity
			if total<0{return errf(422,"purchase order total is too large")}
		}
		if _,err=tx.Exec(`DELETE FROM purchase_order_items WHERE tenant_id=? AND purchase_order_id=?`,tenant,id);err!=nil{return err}
		for _,line:=range in.Items{
			if _,err=tx.Exec(`INSERT INTO purchase_order_items(tenant_id,purchase_order_id,product_id,quantity_ordered,quantity_received,unit_cost_cents) VALUES(?,?,?,?,0,?)`,tenant,id,line.ProductID,line.Quantity,toCents(line.UnitCost));err!=nil{return err}
		}
		now:=ts(time.Now())
		res,err:=tx.Exec(`UPDATE purchase_orders SET supplier_id=?,branch_id=?,notes=?,subtotal_cents=?,updated_at=? WHERE id=? AND tenant_id=? AND status='draft'`,in.SupplierID,in.BranchID,in.Notes,total,now,id,tenant)
		if err!=nil{return err}
		n,err:=res.RowsAffected();if err!=nil{return err};if n==0{return errf(409,"only draft purchase orders can be edited")}
		return nil
	})
	if e!=nil{return e}
	o,e:=loadPurchaseOrder(s.db,id,tenant);if e!=nil{return e}
	return writeJSON(w,200,o)
}

func (s *Server) listPurchaseOrders(w http.ResponseWriter,r *http.Request) error {
	p:=newParams(r);status:=p.str("status");limit,offset:=p.page(50,200);if p.err!=nil{return p.err}
	switch status{case "","draft","ordered","partially_received","received","cancelled":default:return errf(400,"invalid purchase order status")}
	wh:=where{};wh.add("tenant_id=?",tenantIDFromRequest(r));if status!=""{wh.add("status=?",status)}
	ids,e:=queryAll(s.db,func(rows *sql.Rows)(int64,error){var id int64;err:=rows.Scan(&id);return id,err},`SELECT id FROM purchase_orders`+wh.sql()+` ORDER BY id DESC LIMIT ? OFFSET ?`,append(wh.args,limit,offset)...);if e!=nil{return e}
	out:=make([]*PurchaseOrder,0,len(ids));for _,id:=range ids{o,err:=loadPurchaseOrder(s.db,id,tenantIDFromRequest(r));if err!=nil{return err};out=append(out,o)};return writeJSON(w,200,out)
}
func (s *Server) getPurchaseOrder(w http.ResponseWriter,r *http.Request) error {id,e:=pathID(r);if e!=nil{return e};o,e:=loadPurchaseOrder(s.db,id,tenantIDFromRequest(r));if e!=nil{return e};return writeJSON(w,200,o)}
func (s *Server) submitPurchaseOrder(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	res,e:=s.db.Exec(`UPDATE purchase_orders SET status='ordered',updated_at=? WHERE id=? AND tenant_id=? AND status='draft'`,ts(time.Now()),id,tenant);if e!=nil{return e};n,_:=res.RowsAffected();if n==0{if _,err:=loadPurchaseOrder(s.db,id,tenant);err!=nil{return err};return errf(409,"only draft purchase orders can be submitted")}
	o,e:=loadPurchaseOrder(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,o)
}
func (s *Server) receivePurchaseOrder(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e}
	var in struct{Items []struct{ItemID int64 `json:"item_id"`;Quantity int64 `json:"quantity"`} `json:"items"`;Reference string `json:"reference"`;Note *string `json:"note"`}
	if e=decode(w,r,&in);e!=nil{return e};if len(in.Items)==0||len(in.Items)>200{return errf(422,"1 to 200 received order lines are required")}
	tenant:=tenantIDFromRequest(r);reference:=strings.TrimSpace(in.Reference);if reference==""{reference=fmt.Sprintf("GRN-%d",time.Now().UnixNano())}
	e=withTx(s.db,func(tx dbtx)error{
		var branch int64;var status string
		err:=tx.QueryRow(`SELECT branch_id,status FROM purchase_orders WHERE id=? AND tenant_id=?`,id,tenant).Scan(&branch,&status);if errors.Is(err,sql.ErrNoRows){return errf(404,"purchase order not found")};if err!=nil{return err}
		if status!="ordered"&&status!="partially_received"{return errf(409,"purchase order must be submitted before receiving")}
		seen:=map[int64]bool{}
		for _,line:=range in.Items{
			if line.ItemID<1||line.Quantity<1||line.Quantity>10000000{return errf(422,"received item and quantity must be positive")}
			if seen[line.ItemID]{return errf(422,"an order line may only appear once per receipt")};seen[line.ItemID]=true
			var product,ordered,received int64
			err=tx.QueryRow(`SELECT product_id,quantity_ordered,quantity_received FROM purchase_order_items WHERE id=? AND purchase_order_id=? AND tenant_id=?`,line.ItemID,id,tenant).Scan(&product,&ordered,&received);if errors.Is(err,sql.ErrNoRows){return errf(404,"purchase order item not found")};if err!=nil{return err}
			if line.Quantity>ordered-received{return errf(409,"received quantity exceeds outstanding quantity")}
			if _,err=changeStock(tx,tenant,branch,product,line.Quantity,"purchase_receive",reference,in.Note);err!=nil{return err}
			if _,err=tx.Exec(`UPDATE purchase_order_items SET quantity_received=quantity_received+? WHERE id=? AND tenant_id=?`,line.Quantity,line.ItemID,tenant);err!=nil{return err}
		}
		var remaining int64;err=tx.QueryRow(`SELECT COUNT(*) FROM purchase_order_items WHERE tenant_id=? AND purchase_order_id=? AND quantity_received<quantity_ordered`,tenant,id).Scan(&remaining);if err!=nil{return err}
		next:="received";if remaining>0{next="partially_received"};_,err=tx.Exec(`UPDATE purchase_orders SET status=?,updated_at=? WHERE id=? AND tenant_id=?`,next,ts(time.Now()),id,tenant);return err
	})
	if e!=nil{return e};o,e:=loadPurchaseOrder(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,o)
}
func (s *Server) cancelPurchaseOrder(w http.ResponseWriter,r *http.Request) error {
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	res,e:=s.db.Exec(`UPDATE purchase_orders SET status='cancelled',updated_at=? WHERE id=? AND tenant_id=? AND status IN ('draft','ordered') AND NOT EXISTS (SELECT 1 FROM purchase_order_items i WHERE i.tenant_id=purchase_orders.tenant_id AND i.purchase_order_id=purchase_orders.id AND i.quantity_received>0)`,ts(time.Now()),id,tenant);if e!=nil{return e};n,_:=res.RowsAffected();if n==0{if _,err:=loadPurchaseOrder(s.db,id,tenant);err!=nil{return err};return errf(409,"purchase order cannot be cancelled after receiving has started")}
	o,e:=loadPurchaseOrder(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,o)
}
