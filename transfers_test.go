package main

import "testing"

func TestStockTransferRequestDispatchAndPartialReceipt(t *testing.T) {
	c:=newTestClient(t,"")
	var source,destination Branch
	var product Product
	c.expect(201,"POST","/branches",m{"code":"NORTH","name":"North branch"},&source)
	c.expect(201,"POST","/branches",m{"code":"SOUTH","name":"South branch"},&destination)
	c.expect(201,"POST","/products",m{"sku":"MOVE-1","name":"Transfer item","unit_price":25,"cost_price":10},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":source.ID,"product_id":product.ID,"quantity":12},nil)

	var transfer StockTransfer
	c.expect(201,"POST","/stock/transfers",m{"from_branch_id":source.ID,"to_branch_id":destination.ID,"product_id":product.ID,"quantity":8,"notes":"Restock request"},&transfer)
	if transfer.Status!="requested"||transfer.QuantityRequested!=8||transfer.QuantityDispatched!=0 {t.Fatalf("unexpected transfer request: %+v",transfer)}
	var balances []StockOut
	c.expect(200,"GET","/stock?branch_id="+itoa(source.ID),nil,&balances)
	if len(balances)!=1||balances[0].Quantity!=12 {t.Fatalf("request must not move stock: %+v",balances)}

	c.expect(409,"POST","/stock/transfers/"+itoa(transfer.ID)+"/dispatch",nil,nil)
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/approve",nil,&transfer)
	if transfer.Status!="approved" {t.Fatalf("approval failed: %+v",transfer)}
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/dispatch",nil,&transfer)
	if transfer.Status!="in_transit"||transfer.QuantityDispatched!=8 {t.Fatalf("dispatch failed: %+v",transfer)}

	c.expect(422,"POST","/stock/transfers/"+itoa(transfer.ID)+"/receive",m{"quantity":9},nil)
	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/receive",m{"quantity":3},&transfer)
	if transfer.Status!="partially_received"||transfer.QuantityReceived!=3 {t.Fatalf("partial receipt failed: %+v",transfer)}
	c.expect(200,"GET","/stock?branch_id="+itoa(source.ID),nil,&balances)
	if len(balances)!=1||balances[0].Quantity!=4 {t.Fatalf("source balance after dispatch: %+v",balances)}
	c.expect(200,"GET","/stock?branch_id="+itoa(destination.ID),nil,&balances)
	if len(balances)!=1||balances[0].Quantity!=3 {t.Fatalf("destination balance after partial receipt: %+v",balances)}

	c.expect(200,"POST","/stock/transfers/"+itoa(transfer.ID)+"/receive",m{"quantity":5},&transfer)
	if transfer.Status!="received"||transfer.QuantityReceived!=8 {t.Fatalf("final receipt failed: %+v",transfer)}
	c.expect(409,"POST","/stock/transfers/"+itoa(transfer.ID)+"/receive",m{"quantity":1},nil)
	c.expect(409,"POST","/stock/transfers/"+itoa(transfer.ID)+"/dispatch",nil,nil)

	var listed []StockTransfer
	c.expect(200,"GET","/stock/transfers?status=received",nil,&listed)
	if len(listed)!=1||listed[0].ID!=transfer.ID {t.Fatalf("transfer history/filter failed: %+v",listed)}
	var movements []Movement
	c.expect(200,"GET","/stock/movements?type=transfer_out",nil,&movements)
	if len(movements)!=1||movements[0].QuantityChange!=-8 {t.Fatalf("dispatch movement missing: %+v",movements)}
	c.expect(200,"GET","/stock/movements?type=transfer_in",nil,&movements)
	if len(movements)!=2||movements[0].QuantityChange!=5||movements[1].QuantityChange!=3 {t.Fatalf("receipt movements missing: %+v",movements)}
}

func TestStockTransferCannotDispatchMoreThanAvailable(t *testing.T) {
	c:=newTestClient(t,"")
	var a,b Branch
	var p Product
	c.expect(201,"POST","/branches",m{"code":"SRC","name":"Source"},&a)
	c.expect(201,"POST","/branches",m{"code":"DST","name":"Destination"},&b)
	c.expect(201,"POST","/products",m{"sku":"LIMIT-1","name":"Limited item","unit_price":10},&p)
	c.expect(201,"POST","/stock/receive",m{"branch_id":a.ID,"product_id":p.ID,"quantity":2},nil)
	var tr StockTransfer
	c.expect(201,"POST","/stock/transfers",m{"from_branch_id":a.ID,"to_branch_id":b.ID,"product_id":p.ID,"quantity":2},&tr)
	c.expect(200,"POST","/stock/transfers/"+itoa(tr.ID)+"/approve",nil,&tr)
	c.expect(200,"POST","/stock/adjust",m{"branch_id":a.ID,"product_id":p.ID,"quantity_change":-1,"note":"Sale before dispatch"},nil)
	c.expect(409,"POST","/stock/transfers/"+itoa(tr.ID)+"/dispatch",nil,nil)
	c.expect(200,"GET","/stock/transfers/"+itoa(tr.ID),nil,nil)
}
