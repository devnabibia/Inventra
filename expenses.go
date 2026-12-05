package main

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

type Expense struct {
	ID int64 `json:"id"`
	BranchID *int64 `json:"branch_id"`
	BranchName *string `json:"branch_name"`
	Category string `json:"category"`
	Description string `json:"description"`
	Amount float64 `json:"amount"`
	SpentAt string `json:"spent_at"`
	CreatedAt string `json:"created_at"`
	VoidedAt *string `json:"voided_at"`
}
func scanExpense(sc scanner)(*Expense,error){var v Expense;var cents int64;e:=sc.Scan(&v.ID,&v.BranchID,&v.BranchName,&v.Category,&v.Description,&cents,&v.SpentAt,&v.CreatedAt,&v.VoidedAt);v.Amount=money(cents);return &v,e}
const expenseCols=`e.id,e.branch_id,b.name,e.category,e.description,e.amount_cents,e.spent_at,e.created_at,e.voided_at`
func (s *Server) createExpense(w http.ResponseWriter,r *http.Request)error{
	var in struct{BranchID *int64 `json:"branch_id"`;Category string `json:"category"`;Description string `json:"description"`;Amount float64 `json:"amount"`;SpentAt string `json:"spent_at"`}
	if e:=decode(w,r,&in);e!=nil{return e};in.Category=strings.TrimSpace(in.Category);in.Description=strings.TrimSpace(in.Description)
	if in.Category==""||len(in.Category)>60{return errf(422,"expense category is required (max 60 characters)")};if in.Description==""||len(in.Description)>500{return errf(422,"description is required (max 500 characters)")};if !validMoney(in.Amount)||in.Amount<=0{return errf(422,"amount must be greater than zero")}
	spent:=ts(time.Now());if in.SpentAt!=""{d,e:=time.Parse("2006-01-02",in.SpentAt);if e!=nil{return errf(422,"spent_at must use YYYY-MM-DD")};spent=ts(d)}
	tenant:=tenantIDFromRequest(r)
	if in.BranchID!=nil{if *in.BranchID<1{return errf(422,"branch_id must be positive")};if _,e:=activeBranch(s.db,*in.BranchID,tenant);e!=nil{return e}}
	id,e:=insertID(s.db,s.db.dialect,`INSERT INTO expenses(tenant_id,branch_id,category,description,amount_cents,spent_at,created_at) VALUES(?,?,?,?,?,?,?)`,tenant,in.BranchID,in.Category,in.Description,toCents(in.Amount),spent,ts(time.Now()));if e!=nil{return e}
	v,e:=s.getExpense(id,tenant);if e!=nil{return e};return writeJSON(w,201,v)
}
func (s *Server) getExpense(id,tenant int64)(*Expense,error){v,e:=scanExpense(s.db.QueryRow(`SELECT `+expenseCols+` FROM expenses e LEFT JOIN branches b ON b.id=e.branch_id AND b.tenant_id=e.tenant_id WHERE e.id=? AND e.tenant_id=?`,id,tenant));if errors.Is(e,sql.ErrNoRows){return nil,errf(404,"expense not found")};return v,e}
func (s *Server) listExpenses(w http.ResponseWriter,r *http.Request)error{
	p:=newParams(r);branch:=p.id("branch_id");category:=p.str("category");includeVoided:=p.boolean("include_voided",false);lo,hi:=p.dateRange();limit,offset:=p.page(50,500);if p.err!=nil{return p.err}
	wh:=where{};wh.add("e.tenant_id=?",tenantIDFromRequest(r));wh.add("e.spent_at>=? AND e.spent_at<?",lo,hi);wh.optID("e.branch_id",branch);if category!=""{wh.add("e.category=?",category)};if !includeVoided{wh.add("e.voided_at IS NULL")}
	rows,e:=queryAll(s.db,func(rows *sql.Rows)(*Expense,error){return scanExpense(rows)},`SELECT `+expenseCols+` FROM expenses e LEFT JOIN branches b ON b.id=e.branch_id AND b.tenant_id=e.tenant_id`+wh.sql()+` ORDER BY e.spent_at DESC,e.id DESC LIMIT ? OFFSET ?`,append(wh.args,limit,offset)...);if e!=nil{return e};return writeJSON(w,200,rows)
}
func (s *Server) voidExpense(w http.ResponseWriter,r *http.Request)error{
	id,e:=pathID(r);if e!=nil{return e};tenant:=tenantIDFromRequest(r)
	res,e:=s.db.Exec(`UPDATE expenses SET voided_at=? WHERE id=? AND tenant_id=? AND voided_at IS NULL`,ts(time.Now()),id,tenant);if e!=nil{return e};n,_:=res.RowsAffected();if n==0{if _,err:=s.getExpense(id,tenant);err!=nil{return err};return errf(409,"expense is already voided")}
	v,e:=s.getExpense(id,tenant);if e!=nil{return e};return writeJSON(w,200,v)
}
func (s *Server) financialSummary(w http.ResponseWriter,r *http.Request)error{
	p:=newParams(r);branch:=p.id("branch_id");lo,hi:=p.dateRange();if p.err!=nil{return p.err};tenant:=tenantIDFromRequest(r)
	salesWhere:=where{};salesWhere.add("tenant_id=? AND status='completed' AND created_at>=? AND created_at<?",tenant,lo,hi);salesWhere.optID("branch_id",branch)
	var revenue,orders,cost,expenses,expenseCount int64
	if e:=s.db.QueryRow(`SELECT COALESCE(SUM(total_cents),0),COUNT(*) FROM sales`+salesWhere.sql(),salesWhere.args...).Scan(&revenue,&orders);e!=nil{return e}
	costWhere:=where{};costWhere.add("s.tenant_id=? AND s.status='completed' AND s.created_at>=? AND s.created_at<?",tenant,lo,hi);costWhere.optID("s.branch_id",branch)
	if e:=s.db.QueryRow(`SELECT COALESCE(SUM(si.quantity*si.unit_cost_cents),0) FROM sale_items si JOIN sales s ON s.id=si.sale_id AND s.tenant_id=si.tenant_id`+costWhere.sql(),costWhere.args...).Scan(&cost);e!=nil{return e}
	expenseWhere:=where{};expenseWhere.add("tenant_id=? AND voided_at IS NULL AND spent_at>=? AND spent_at<?",tenant,lo,hi);expenseWhere.optID("branch_id",branch)
	if e:=s.db.QueryRow(`SELECT COALESCE(SUM(amount_cents),0),COUNT(*) FROM expenses`+expenseWhere.sql(),expenseWhere.args...).Scan(&expenses,&expenseCount);e!=nil{return e}
	returnWhere:=where{};returnWhere.add("tenant_id=? AND created_at>=? AND created_at<?",tenant,lo,hi);returnWhere.optID("branch_id",branch)
	var refunds int64
	if e:=s.db.QueryRow(`SELECT COALESCE(SUM(refund_cents),0) FROM sale_returns`+returnWhere.sql(),returnWhere.args...).Scan(&refunds);e!=nil{return e}
	returnedCostWhere:=where{};returnedCostWhere.add("sr.tenant_id=? AND sr.restock=1 AND sr.created_at>=? AND sr.created_at<?",tenant,lo,hi);returnedCostWhere.optID("sr.branch_id",branch)
	var returnedCost int64
	if e:=s.db.QueryRow(`SELECT COALESCE(SUM(ri.quantity*ri.unit_cost_cents),0) FROM sale_return_items ri JOIN sale_returns sr ON sr.id=ri.return_id AND sr.tenant_id=ri.tenant_id`+returnedCostWhere.sql(),returnedCostWhere.args...).Scan(&returnedCost);e!=nil{return e}
	revenue-=refunds;cost-=returnedCost
	gross:=revenue-cost
	return writeJSON(w,200,map[string]any{
		"date_from":lo,"date_to":hi,"orders":orders,"revenue":money(revenue),
		"cost_of_goods":money(cost),"gross_profit":money(gross),"refunds":money(refunds),"expenses":money(expenses),
		"net_profit":money(gross-expenses),"expense_count":expenseCount,
	})
}
