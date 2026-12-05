package main

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

type Customer struct {
	ID int64 `json:"id"`
	Name string `json:"name"`
	Phone *string `json:"phone"`
	Email *string `json:"email"`
	Address *string `json:"address"`
	TaxNumber *string `json:"tax_number"`
	Notes *string `json:"notes"`
	IsActive bool `json:"is_active"`
	SalesCount int64 `json:"sales_count"`
	TotalSpent float64 `json:"total_spent"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}
func getCustomer(q dbtx,id,tenant int64)(*Customer,error){
	var v Customer
	e:=q.QueryRow(`SELECT id,name,phone,email,address,tax_number,notes,is_active,created_at,updated_at FROM customers WHERE id=? AND tenant_id=?`,id,tenant).Scan(&v.ID,&v.Name,&v.Phone,&v.Email,&v.Address,&v.TaxNumber,&v.Notes,&v.IsActive,&v.CreatedAt,&v.UpdatedAt)
	if errors.Is(e,sql.ErrNoRows){return nil,errf(404,"customer not found")};return &v,e
}
func (s *Server) createCustomer(w http.ResponseWriter,r *http.Request) error{
	var in struct{Name string `json:"name"`;Phone *string `json:"phone"`;Email *string `json:"email"`;Address *string `json:"address"`;TaxNumber *string `json:"tax_number"`;Notes *string `json:"notes"`}
	if e:=decode(w,r,&in);e!=nil{return e};in.Name=strings.TrimSpace(in.Name)
	if in.Name==""||len(in.Name)>120{return errf(422,"customer name is required (max 120 characters)")}
	if in.Email!=nil{v:=strings.TrimSpace(*in.Email);in.Email=&v;if v==""{in.Email=nil}}
	if in.Phone!=nil{v:=strings.TrimSpace(*in.Phone);in.Phone=&v;if v==""{in.Phone=nil}}
	now:=ts(time.Now());tenant:=tenantIDFromRequest(r)
	id,e:=insertID(s.db,s.db.dialect,`INSERT INTO customers(tenant_id,name,phone,email,address,tax_number,notes,is_active,created_at,updated_at) VALUES(?,?,?,?,?,?,?,1,?,?)`,tenant,in.Name,in.Phone,in.Email,in.Address,in.TaxNumber,in.Notes,now,now)
	if e!=nil{return e};v,e:=getCustomer(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,201,v)
}
func (s *Server) listCustomers(w http.ResponseWriter,r *http.Request) error{
	p:=newParams(r);q:=p.str("q");active:=p.boolean("active_only",true);limit,offset:=p.page(50,500);if p.err!=nil{return p.err}
	wh:=where{};wh.add("c.tenant_id=?",tenantIDFromRequest(r));if q!=""{like:="%"+escapeLike(q)+"%";wh.add("(c.name LIKE ? OR c.phone LIKE ? OR c.email LIKE ?)",like,like,like)};if active{wh.add("c.is_active=1")}
	out,e:=queryAll(s.db,func(rows *sql.Rows)(*Customer,error){var v Customer;var spent int64;err:=rows.Scan(&v.ID,&v.Name,&v.Phone,&v.Email,&v.Address,&v.TaxNumber,&v.Notes,&v.IsActive,&v.SalesCount,&spent,&v.CreatedAt,&v.UpdatedAt);v.TotalSpent=money(spent);return &v,err},
		`SELECT c.id,c.name,c.phone,c.email,c.address,c.tax_number,c.notes,c.is_active,
		COUNT(s.id),COALESCE(SUM(CASE WHEN s.status='completed' THEN s.total_cents ELSE 0 END),0),c.created_at,c.updated_at
		FROM customers c LEFT JOIN sales s ON s.customer_id=c.id AND s.tenant_id=c.tenant_id`+wh.sql()+` GROUP BY c.id ORDER BY c.name LIMIT ? OFFSET ?`,append(wh.args,limit,offset)...)
	if e!=nil{return e};return writeJSON(w,200,out)
}
func (s *Server) updateCustomer(w http.ResponseWriter,r *http.Request) error{
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	var in struct{Name *string `json:"name"`;Phone *string `json:"phone"`;Email *string `json:"email"`;Address *string `json:"address"`;TaxNumber *string `json:"tax_number"`;Notes *string `json:"notes"`;IsActive *bool `json:"is_active"`}
	if e=decode(w,r,&in);e!=nil{return e};if _,e=getCustomer(s.db,id,tenant);e!=nil{return e}
	var set setter
	if in.Name!=nil{v:=strings.TrimSpace(*in.Name);if v==""||len(v)>120{return errf(422,"customer name is required (max 120 characters)")};set.add("name",v)}
	if in.Phone!=nil{v:=strings.TrimSpace(*in.Phone);set.add("phone",nz(v))}
	if in.Email!=nil{v:=strings.TrimSpace(*in.Email);set.add("email",nz(v))}
	if in.Address!=nil{set.add("address",in.Address)};if in.TaxNumber!=nil{set.add("tax_number",in.TaxNumber)};if in.Notes!=nil{set.add("notes",in.Notes)};if in.IsActive!=nil{set.add("is_active",boolInt(*in.IsActive))}
	set.add("updated_at",ts(time.Now()));if e=set.apply(s.db,"customers",id,tenant);e!=nil{return e};v,e:=getCustomer(s.db,id,tenant);if e!=nil{return e};return writeJSON(w,200,v)
}
func (s *Server) customerSales(w http.ResponseWriter,r *http.Request) error{
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r);if _,e=getCustomer(s.db,id,tenant);e!=nil{return e}
	p:=newParams(r);limit,offset:=p.page(50,500);if p.err!=nil{return p.err}
	rows,e:=queryAll(s.db,func(rows *sql.Rows)(*Sale,error){return scanSale(rows)},`SELECT `+saleCols+` FROM sales WHERE tenant_id=? AND customer_id=? ORDER BY id DESC LIMIT ? OFFSET ?`,tenant,id,limit,offset);if e!=nil{return e}
	if e=loadItems(s.db,tenant,rows);e!=nil{return e};if e=loadPayments(s.db,tenant,rows);e!=nil{return e};return writeJSON(w,200,rows)
}
