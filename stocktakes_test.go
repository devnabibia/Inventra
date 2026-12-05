package main

import "testing"

func TestStocktakeAppliesPhysicalCountAgainstLiveStock(t *testing.T) {
	c:=newTestClient(t,"")
	var branch Branch
	var product Product
	c.expect(201,"POST","/branches",m{"code":"COUNT","name":"Count branch"},&branch)
	c.expect(201,"POST","/products",m{"sku":"COUNT-1","name":"Counted product","unit_price":10,"cost_price":6},&product)
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":10},nil)

	var count Stocktake
	c.expect(201,"POST","/stocktakes",m{
		"branch_id":branch.ID,"notes":"Monthly physical count",
		"items":[]m{{"product_id":product.ID,"counted_quantity":7}},
	},&count)
	if count.Status!="draft"||len(count.Items)!=1||count.Items[0].ExpectedQuantity!=10||count.Items[0].Variance!=-3 {
		t.Fatalf("unexpected stocktake draft: %+v",count)
	}

	// Simulate a stock movement after counting began. Applying the physical
	// count must reconcile against the current ledger, not the old snapshot.
	c.expect(201,"POST","/stock/receive",m{"branch_id":branch.ID,"product_id":product.ID,"quantity":5},nil)
	c.expect(200,"POST","/stocktakes/"+itoa(count.ID)+"/apply",nil,&count)
	if count.Status!="applied"||count.Items[0].ExpectedQuantity!=15||count.Items[0].CountedQuantity!=7||count.Items[0].Variance!=-8 {
		t.Fatalf("stocktake did not reconcile current stock: %+v",count)
	}
	var stock []StockOut
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if len(stock)!=1||stock[0].Quantity!=7 {t.Fatalf("stock after count = %+v, want 7",stock)}
	var movements []Movement
	c.expect(200,"GET","/stock/movements?branch_id="+itoa(branch.ID)+"&type=stocktake_adjust",nil,&movements)
	if len(movements)!=1||movements[0].QuantityChange!=-8 {t.Fatalf("stocktake ledger entry wrong: %+v",movements)}
	c.expect(409,"POST","/stocktakes/"+itoa(count.ID)+"/apply",nil,nil)

	var cancelled Stocktake
	c.expect(201,"POST","/stocktakes",m{"branch_id":branch.ID,"items":[]m{{"product_id":product.ID,"counted_quantity":7}}},&cancelled)
	c.expect(200,"POST","/stocktakes/"+itoa(cancelled.ID)+"/cancel",nil,&cancelled)
	if cancelled.Status!="cancelled" {t.Fatalf("stocktake cancel failed: %+v",cancelled)}
	c.expect(409,"POST","/stocktakes/"+itoa(cancelled.ID)+"/apply",nil,nil)
	c.expect(422,"POST","/stocktakes",m{"branch_id":branch.ID,"items":[]m{
		{"product_id":product.ID,"counted_quantity":7},{"product_id":product.ID,"counted_quantity":8},
	}},nil)
	c.expect(422,"POST","/stocktakes",m{"branch_id":branch.ID,"items":[]m{{"product_id":product.ID,"counted_quantity":-1}}},nil)
	var list []Stocktake
	c.expect(200,"GET","/stocktakes?status=applied",nil,&list)
	if len(list)!=1||list[0].ID!=count.ID {t.Fatalf("stocktake status filter failed: %+v",list)}
}
