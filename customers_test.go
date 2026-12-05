package main

import "testing"

func TestCustomerDirectoryAndSalesHistory(t *testing.T) {
	c:=newTestClient(t,"")
	var branch Branch
	var product Product
	var customer Customer
	c.expect(201,"POST","/branches",m{"code":"CUST","name":"Customer branch"},&branch)
	c.expect(201,"POST","/products",m{"sku":"CUST-1","name":"Customer product","unit_price":25,"cost_price":12},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":10},nil)
	c.expect(201,"POST","/customers",m{"name":"Amina Otieno","phone":"0712345678","email":"amina@example.test","tax_number":"A001"},&customer)
	if customer.ID<1||customer.Name!="Amina Otieno"||!customer.IsActive{t.Fatalf("unexpected customer: %+v",customer)}
	var sale Sale
	c.expect(201,"POST","/sales",m{"branch_id":branch.ID,"customer_id":customer.ID,"items":[]m{{"product_id":product.ID,"quantity":2}}},&sale)
	if sale.CustomerID==nil||*sale.CustomerID!=customer.ID||sale.Customer==nil||*sale.Customer!="Amina Otieno"{t.Fatalf("sale not linked to customer: %+v",sale)}
	var listed []Customer
	c.expect(200,"GET","/customers?q=Amina",nil,&listed)
	if len(listed)!=1||listed[0].SalesCount!=1||listed[0].TotalSpent!=50{t.Fatalf("customer aggregates wrong: %+v",listed)}
	var history []Sale
	c.expect(200,"GET","/customers/"+itoa(customer.ID)+"/sales",nil,&history)
	if len(history)!=1||history[0].ID!=sale.ID{t.Fatalf("customer sales history wrong: %+v",history)}
	c.expect(200,"PATCH","/customers/"+itoa(customer.ID),m{"phone":"0799999999","notes":"Preferred customer"},&customer)
	if customer.Phone==nil||*customer.Phone!="0799999999"{t.Fatalf("customer update failed: %+v",customer)}
	c.expect(200,"PATCH","/customers/"+itoa(customer.ID),m{"is_active":false},&customer)
	c.expect(409,"POST","/sales",m{"branch_id":branch.ID,"customer_id":customer.ID,"items":[]m{{"product_id":product.ID,"quantity":1}}},nil)
	c.expect(404,"GET","/customers/999999/sales",nil,nil)
	c.expect(422,"POST","/customers",m{"name":" "},nil)
}
