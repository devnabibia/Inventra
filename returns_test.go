package main

import "testing"

func TestPartialSaleReturnsAndRefundLedger(t *testing.T){
	c:=newTestClient(t,"")
	var branch Branch;var product Product
	c.expect(201,"POST","/branches",m{"code":"RET","name":"Returns branch"},&branch)
	c.expect(201,"POST","/products",m{"sku":"RET-1","name":"Returnable item","unit_price":20,"cost_price":10},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":10},nil)
	var sale Sale
	c.expect(201,"POST","/sales",m{"branch_id":branch.ID,"items":[]m{{"product_id":product.ID,"quantity":5}}},&sale)
	if len(sale.Items)!=1||sale.Items[0].ID<1{t.Fatalf("sale item ID missing: %+v",sale)}
	var returned SaleReturn
	c.expect(201,"POST","/sales/"+itoa(sale.ID)+"/returns",m{
		"reason":"Customer changed their mind","refund_method":"cash","restock":true,
		"items":[]m{{"sale_item_id":sale.Items[0].ID,"quantity":2}},
	},&returned)
	if returned.RefundAmount!=40||!returned.Restocked||len(returned.Items)!=1{t.Fatalf("unexpected return: %+v",returned)}
	var stock []StockOut
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if len(stock)!=1||stock[0].Quantity!=7{t.Fatalf("returned stock was not restored: %+v",stock)}
	// Only the remaining three units can be returned.
	c.expect(409,"POST","/sales/"+itoa(sale.ID)+"/returns",m{
		"reason":"Too many","refund_method":"cash","items":[]m{{"sale_item_id":sale.Items[0].ID,"quantity":4}},
	},nil)
	var second SaleReturn
	c.expect(201,"POST","/sales/"+itoa(sale.ID)+"/returns",m{
		"reason":"Damaged and not restocked","refund_method":"mpesa","restock":false,
		"items":[]m{{"sale_item_id":sale.Items[0].ID,"quantity":3}},
	},&second)
	if second.RefundAmount!=60||second.Restocked{t.Fatalf("unexpected second return: %+v",second)}
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if stock[0].Quantity!=7{t.Fatalf("non-restocked return changed stock: %+v",stock)}
	var history []*SaleReturn
	c.expect(200,"GET","/sales/"+itoa(sale.ID)+"/returns",nil,&history)
	if len(history)!=2{t.Fatalf("return history length=%d",len(history))}
	c.expect(409,"POST","/sales/"+itoa(sale.ID)+"/void",nil,nil)
	var summary map[string]any
	c.expect(200,"GET","/reports/financial-summary",nil,&summary)
	if summary["refunds"].(float64)!=100||summary["revenue"].(float64)!=0||summary["cost_of_goods"].(float64)!=30{
		t.Fatalf("financial summary did not account for returns: %+v",summary)
	}
	c.expect(422,"POST","/sales/"+itoa(sale.ID)+"/returns",m{"reason":"bad","refund_method":"bitcoin","items":[]m{{"sale_item_id":sale.Items[0].ID,"quantity":1}}},nil)
}
