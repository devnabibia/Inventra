package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func getCSV(t *testing.T,c *client,path string)string{
	t.Helper();req,err:=http.NewRequest(http.MethodGet,c.base+path,nil);if err!=nil{t.Fatal(err)}
	if c.key!=""{req.Header.Set("X-API-Key",c.key)}
	resp,err:=http.DefaultClient.Do(req);if err!=nil{t.Fatal(err)};defer resp.Body.Close()
	if resp.StatusCode!=http.StatusOK{b,_:=io.ReadAll(resp.Body);t.Fatalf("GET %s status=%d body=%s",path,resp.StatusCode,b)}
	if !strings.Contains(resp.Header.Get("Content-Type"),"text/csv"){t.Fatalf("wrong content type: %s",resp.Header.Get("Content-Type"))}
	body,err:=io.ReadAll(resp.Body);if err!=nil{t.Fatal(err)};return string(body)
}
func TestCSVExportsAndFormulaInjectionProtection(t *testing.T){
	c:=newTestClient(t,"")
	var branch Branch;var product Product
	c.expect(201,"POST","/branches",m{"code":"CSV","name":"CSV Branch"},&branch)
	c.expect(201,"POST","/products",m{"sku":"CSV-1","name":"CSV Product","unit_price":20,"cost_price":10},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":4},nil)
	c.expect(201,"POST","/sales",m{"branch_id":branch.ID,"customer":"=HYPERLINK(\"https://evil.test\")","items":[]m{{"product_id":product.ID,"quantity":1}}},nil)
	c.expect(201,"POST","/expenses",m{"branch_id":branch.ID,"category":"Utilities","description":"Electricity","amount":5},nil)
	sales:=getCSV(t,c,"/exports/sales.csv")
	if !strings.Contains(sales,"sale_id,branch,customer,status,total_kes,created_at")||!strings.Contains(sales,"'=HYPERLINK"){t.Fatalf("sales CSV missing data or formula protection: %s",sales)}
	stock:=getCSV(t,c,"/exports/stock.csv")
	if !strings.Contains(stock,"CSV Branch")||!strings.Contains(stock,"CSV Product"){t.Fatalf("stock CSV missing data: %s",stock)}
	expenses:=getCSV(t,c,"/exports/expenses.csv")
	if !strings.Contains(expenses,"Electricity")||!strings.Contains(expenses,"5.00"){t.Fatalf("expenses CSV missing data: %s",expenses)}
}
