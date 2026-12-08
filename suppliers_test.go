package main

import (
	"testing"
)

func TestSupplierPurchaseOrderReceivingLifecycle(t *testing.T) {
	c := newTestClient(t, "")
	var branch Branch
	var product Product
	var supplier Supplier
	c.expect(201, "POST", "/branches", m{"code":"PO-BR","name":"Purchasing branch"}, &branch)
	c.expect(201, "POST", "/products", m{"sku":"PO-TEA","name":"Tea","unit_price":5,"cost_price":3}, &product)
	c.expect(201, "POST", "/suppliers", m{"name":"Tea Wholesalers","phone":"0700000000"}, &supplier)
	if supplier.Name != "Tea Wholesalers" || !supplier.IsActive { t.Fatalf("unexpected supplier: %+v", supplier) }

	// Supplier records can be edited and safely deactivated/reactivated.
	c.expect(200, "PATCH", "/suppliers/"+itoa(supplier.ID), m{
		"phone": "0712345678", "address": "Nakuru", "contact_name": "Jane",
	}, &supplier)
	if supplier.Phone == nil || *supplier.Phone != "0712345678" || supplier.Address == nil || *supplier.Address != "Nakuru" || supplier.ContactName == nil || *supplier.ContactName != "Jane" {
		t.Fatalf("supplier update was not persisted: %+v", supplier)
	}
	c.expect(200, "PATCH", "/suppliers/"+itoa(supplier.ID), m{"is_active": false}, &supplier)
	if supplier.IsActive { t.Fatal("supplier should be inactive after deactivation") }
	c.expect(409, "POST", "/purchase-orders", m{
		"supplier_id": supplier.ID, "branch_id": branch.ID,
		"items": []m{{"product_id": product.ID, "quantity": 1, "unit_cost": 2}},
	}, nil)
	c.expect(200, "PATCH", "/suppliers/"+itoa(supplier.ID), m{"is_active": true}, &supplier)
	if !supplier.IsActive { t.Fatal("supplier should be active after reactivation") }

	// A single purchase order must support more than ten distinct products.
	manyLines := make([]m, 0, 12)
	for i := 1; i <= 12; i++ {
		var extra Product
		c.expect(201, "POST", "/products", m{
			"sku": "PO-ITEM-" + itoa(int64(i)), "name": "PO item " + itoa(int64(i)),
			"unit_price": 10, "cost_price": 7,
		}, &extra)
		manyLines = append(manyLines, m{"product_id": extra.ID, "quantity": 1, "unit_cost": 7})
	}
	var largeOrder PurchaseOrder
	c.expect(201, "POST", "/purchase-orders", m{
		"supplier_id": supplier.ID, "branch_id": branch.ID, "items": manyLines,
	}, &largeOrder)
	if len(largeOrder.Items) != 12 {
		t.Fatalf("expected 12 product lines in one PO, got %d", len(largeOrder.Items))
	}
	c.expect(200, "POST", "/purchase-orders/"+itoa(largeOrder.ID)+"/cancel", nil, &largeOrder)

	var order PurchaseOrder
	c.expect(201, "POST", "/purchase-orders", m{
		"supplier_id":supplier.ID, "branch_id":branch.ID,
		"items":[]m{{"product_id":product.ID,"quantity":10,"unit_cost":2.75}},
	}, &order)
	if order.Status!="draft" || order.Subtotal!=27.5 || len(order.Items)!=1 { t.Fatalf("unexpected draft PO: %+v",order) }
	if order.Items[0].QuantityReceived!=0 { t.Fatalf("new PO has received quantity: %+v",order.Items[0]) }

	// Draft orders can be edited without changing their identity or receiving stock.
	c.expect(200, "PATCH", "/purchase-orders/"+itoa(order.ID), m{
		"supplier_id": supplier.ID, "branch_id": branch.ID, "notes": "Updated delivery terms",
		"items": []m{{"product_id": product.ID, "quantity": 10, "unit_cost": 3.00}},
	}, &order)
	if order.Status != "draft" || order.Notes == nil || *order.Notes != "Updated delivery terms" || order.Subtotal != 30 || order.Items[0].QuantityOrdered != 10 {
		t.Fatalf("draft purchase order edit was not persisted: %+v", order)
	}

	c.expect(200,"POST","/purchase-orders/"+itoa(order.ID)+"/submit",nil,&order)
	c.expect(409, "PATCH", "/purchase-orders/"+itoa(order.ID), m{
		"supplier_id": supplier.ID, "branch_id": branch.ID,
		"items": []m{{"product_id": product.ID, "quantity": 10, "unit_cost": 3}},
	}, nil)
	if order.Status!="ordered" { t.Fatalf("submit status=%s",order.Status) }
	c.expect(409,"POST","/purchase-orders/"+itoa(order.ID)+"/submit",nil,nil)

	// A receipt larger than the outstanding quantity must fail without stock changes.
	c.expect(409,"POST","/purchase-orders/"+itoa(order.ID)+"/receive",m{
		"items":[]m{{"item_id":order.Items[0].ID,"quantity":11}},
	},nil)
	var stock []StockOut
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if len(stock)!=0 { t.Fatalf("failed receipt changed stock: %+v",stock) }

	c.expect(200,"POST","/purchase-orders/"+itoa(order.ID)+"/receive",m{
		"reference":"GRN-001","items":[]m{{"item_id":order.Items[0].ID,"quantity":6}},
	},&order)
	if order.Status!="partially_received" || order.Items[0].QuantityReceived!=6 { t.Fatalf("partial receipt wrong: %+v",order) }
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if len(stock)!=1 || stock[0].Quantity!=6 { t.Fatalf("stock after partial receipt: %+v",stock) }

	// Duplicate order-line IDs in one receipt are rejected.
	c.expect(422,"POST","/purchase-orders/"+itoa(order.ID)+"/receive",m{
		"items":[]m{{"item_id":order.Items[0].ID,"quantity":1},{"item_id":order.Items[0].ID,"quantity":1}},
	},nil)
	c.expect(200,"POST","/purchase-orders/"+itoa(order.ID)+"/receive",m{
		"reference":"GRN-002","items":[]m{{"item_id":order.Items[0].ID,"quantity":4}},
	},&order)
	if order.Status!="received" || order.Items[0].QuantityReceived!=10 { t.Fatalf("final receipt wrong: %+v",order) }
	c.expect(200,"GET","/stock?branch_id="+itoa(branch.ID),nil,&stock)
	if len(stock)!=1 || stock[0].Quantity!=10 { t.Fatalf("final stock wrong: %+v",stock) }
	c.expect(409,"POST","/purchase-orders/"+itoa(order.ID)+"/receive",m{
		"items":[]m{{"item_id":order.Items[0].ID,"quantity":1}},
	},nil)

	// Orders with receipts cannot be cancelled; a clean draft can.
	c.expect(409,"POST","/purchase-orders/"+itoa(order.ID)+"/cancel",nil,nil)
	var draft PurchaseOrder
	c.expect(201,"POST","/purchase-orders",m{
		"supplier_id":supplier.ID,"branch_id":branch.ID,
		"items":[]m{{"product_id":product.ID,"quantity":2,"unit_cost":3}},
	},&draft)
	c.expect(200,"POST","/purchase-orders/"+itoa(draft.ID)+"/cancel",nil,&draft)
	if draft.Status!="cancelled" { t.Fatalf("cancel status=%s",draft.Status) }

	var listed []PurchaseOrder
	c.expect(200,"GET","/purchase-orders?status=received",nil,&listed)
	if len(listed)!=1 || listed[0].ID!=order.ID { t.Fatalf("purchase order filter wrong: %+v",listed) }
	var suppliers []Supplier
	c.expect(200,"GET","/suppliers?q=Wholesalers",nil,&suppliers)
	if len(suppliers)!=1 || suppliers[0].ID!=supplier.ID { t.Fatalf("supplier search wrong: %+v",suppliers) }
	c.expect(422,"POST","/suppliers",m{"name":" "},nil)
}
