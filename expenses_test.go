package main

import "testing"

func TestExpenseLedgerAndFinancialSummary(t *testing.T) {
	c:=newTestClient(t,"")
	var branch Branch
	var product Product
	c.expect(201,"POST","/branches",m{"code":"FIN","name":"Finance branch"},&branch)
	c.expect(201,"POST","/products",m{"sku":"FIN-1","name":"Financial item","unit_price":100,"cost_price":40},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":5},nil)
	c.expect(201,"POST","/sales",m{"branch_id":branch.ID,"items":[]m{{"product_id":product.ID,"quantity":2}}},nil)
	var expense Expense
	c.expect(201,"POST","/expenses",m{"branch_id":branch.ID,"category":"Rent","description":"Shop rent","amount":30,"spent_at":"2026-12-05"},&expense)
	if expense.Amount!=30||expense.BranchID==nil||*expense.BranchID!=branch.ID{t.Fatalf("unexpected expense: %+v",expense)}
	var summary map[string]any
	c.expect(200,"GET","/reports/financial-summary?date_from=2026-12-01&date_to=2026-12-31",nil,&summary)
	if summary["revenue"].(float64)!=200||summary["cost_of_goods"].(float64)!=80||summary["gross_profit"].(float64)!=120||summary["expenses"].(float64)!=30||summary["net_profit"].(float64)!=90{
		t.Fatalf("financial summary wrong: %+v",summary)
	}
	c.expect(200,"POST","/expenses/"+itoa(expense.ID)+"/void",nil,&expense)
	if expense.VoidedAt==nil{t.Fatalf("expense not marked voided: %+v",expense)}
	c.expect(409,"POST","/expenses/"+itoa(expense.ID)+"/void",nil,nil)
	c.expect(200,"GET","/reports/financial-summary?date_from=2026-12-01&date_to=2026-12-31",nil,&summary)
	if summary["expenses"].(float64)!=0||summary["net_profit"].(float64)!=120{t.Fatalf("voided expense still counted: %+v",summary)}
	var listed []Expense
	c.expect(200,"GET","/expenses?date_from=2026-12-01&date_to=2026-12-31&include_voided=true",nil,&listed)
	if len(listed)!=1||listed[0].VoidedAt==nil{t.Fatalf("expense history filter wrong: %+v",listed)}
	c.expect(422,"POST","/expenses",m{"category":"Misc","description":"Invalid amount","amount":0},nil)
}
