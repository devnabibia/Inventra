package main

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func csvSafe(value string) string {
	trimmed:=strings.TrimLeft(value," \t\r\n")
	if trimmed!=""&&strings.ContainsRune("=+-@",rune(trimmed[0])) { return "'"+value }
	return value
}
func newCSV(w http.ResponseWriter,filename string)*csv.Writer{
	w.Header().Set("Content-Type","text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",fmt.Sprintf("attachment; filename=%q",filename))
	w.Header().Set("Cache-Control","no-store")
	return csv.NewWriter(w)
}
func writeCSVError(w http.ResponseWriter,writer *csv.Writer,err error)error{writer.Flush();return err}
func (s *Server) exportSalesCSV(w http.ResponseWriter,r *http.Request)error{
	p:=newParams(r);branch:=p.id("branch_id");lo,hi:=p.dateRange();if p.err!=nil{return p.err}
	wh:=where{};wh.add("s.tenant_id=? AND s.created_at>=? AND s.created_at<?",tenantIDFromRequest(r),lo,hi);wh.optID("s.branch_id",branch)
	rows,e:=s.db.Query(`SELECT s.id,COALESCE(b.name,''),COALESCE(s.customer,''),s.status,s.total_cents,s.created_at FROM sales s LEFT JOIN branches b ON b.id=s.branch_id AND b.tenant_id=s.tenant_id`+wh.sql()+` ORDER BY s.id DESC`,wh.args...);if e!=nil{return e};defer rows.Close()
	writer:=newCSV(w,"inventra-sales.csv");_ = writer.Write([]string{"sale_id","branch","customer","status","total_kes","created_at"})
	for rows.Next(){var id,cents int64;var branchName,customer,status,created string;if e=rows.Scan(&id,&branchName,&customer,&status,&cents,&created);e!=nil{return writeCSVError(w,writer,e)};_ = writer.Write([]string{strconv.FormatInt(id,10),csvSafe(branchName),csvSafe(customer),status,fmt.Sprintf("%.2f",money(cents)),created})}
	if e=rows.Err();e!=nil{return writeCSVError(w,writer,e)};writer.Flush();return writer.Error()
}
func (s *Server) exportStockCSV(w http.ResponseWriter,r *http.Request)error{
	p:=newParams(r);branch:=p.id("branch_id");if p.err!=nil{return p.err}
	wh:=where{};wh.add("st.tenant_id=? AND p.tenant_id=? AND b.tenant_id=?",tenantIDFromRequest(r),tenantIDFromRequest(r),tenantIDFromRequest(r));wh.optID("st.branch_id",branch)
	rows,e:=s.db.Query(`SELECT b.name,p.sku,p.name,st.quantity,p.reorder_level,p.cost_price_cents,p.unit_price_cents FROM stock st JOIN branches b ON b.id=st.branch_id JOIN products p ON p.id=st.product_id`+wh.sql()+` ORDER BY b.name,p.name`,wh.args...);if e!=nil{return e};defer rows.Close()
	writer:=newCSV(w,"inventra-stock.csv");_ = writer.Write([]string{"branch","sku","product","quantity","reorder_level","cost_value_kes","retail_value_kes"})
	for rows.Next(){var branchName,sku,name string;var qty,reorder,cost,price int64;if e=rows.Scan(&branchName,&sku,&name,&qty,&reorder,&cost,&price);e!=nil{return writeCSVError(w,writer,e)};_ = writer.Write([]string{csvSafe(branchName),csvSafe(sku),csvSafe(name),strconv.FormatInt(qty,10),strconv.FormatInt(reorder,10),fmt.Sprintf("%.2f",money(cost*qty)),fmt.Sprintf("%.2f",money(price*qty))})}
	if e=rows.Err();e!=nil{return writeCSVError(w,writer,e)};writer.Flush();return writer.Error()
}
func (s *Server) exportExpensesCSV(w http.ResponseWriter,r *http.Request)error{
	p:=newParams(r);branch:=p.id("branch_id");lo,hi:=p.dateRange();includeVoided:=p.boolean("include_voided",true);if p.err!=nil{return p.err}
	wh:=where{};wh.add("e.tenant_id=? AND e.spent_at>=? AND e.spent_at<?",tenantIDFromRequest(r),lo,hi);wh.optID("e.branch_id",branch);if !includeVoided{wh.add("e.voided_at IS NULL")}
	rows,e:=s.db.Query(`SELECT e.id,COALESCE(b.name,''),e.category,e.description,e.amount_cents,e.spent_at,e.voided_at FROM expenses e LEFT JOIN branches b ON b.id=e.branch_id AND b.tenant_id=e.tenant_id`+wh.sql()+` ORDER BY e.spent_at DESC,e.id DESC`,wh.args...);if e!=nil{return e};defer rows.Close()
	writer:=newCSV(w,"inventra-expenses.csv");_ = writer.Write([]string{"expense_id","branch","category","description","amount_kes","spent_at","status"})
	for rows.Next(){var id,cents int64;var branchName,category,description,spent string;var voided sql.NullString;if e=rows.Scan(&id,&branchName,&category,&description,&cents,&spent,&voided);e!=nil{return writeCSVError(w,writer,e)};status:="active";if voided.Valid{status="voided"};_ = writer.Write([]string{strconv.FormatInt(id,10),csvSafe(branchName),csvSafe(category),csvSafe(description),fmt.Sprintf("%.2f",money(cents)),spent,status})}
	if e=rows.Err();e!=nil{return writeCSVError(w,writer,e)};writer.Flush();return writer.Error()
}
