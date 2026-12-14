package main

import (
	"database/sql"
	"net/http"
)

// POSCatalogSnapshot is a tenant-scoped, read-only view of one active branch.
// Inventra IDs remain the stable identifiers used by the Rust POS client.
type POSCatalogSnapshot struct {
	Branch   *Branch    `json:"branch"`
	Products []*Product `json:"products"`
	Stock    []StockOut `json:"stock"`
}

// posCatalogSnapshot lets an authenticated POS client load its branch, active
// products, and branch stock in one request. Checkout remains on POST /sales.
func (s *Server) posCatalogSnapshot(w http.ResponseWriter, r *http.Request) error {
	p := newParams(r)
	branchID := p.id("branch_id")
	limit, offset := p.page(500, 500)
	if p.err != nil {
		return p.err
	}
	if branchID == nil || *branchID < 1 {
		return errf(http.StatusUnprocessableEntity, "branch_id is required")
	}

	branch, err := activeBranch(s.db, *branchID, tenantIDFromRequest(r))
	if err != nil {
		return err
	}

	var productWhere where
	productWhere.add("tenant_id = ? AND is_active = 1", tenantIDFromRequest(r))
	products, err := queryAll(s.db, func(rows *sql.Rows) (*Product, error) {
		return scanProduct(rows)
	}, `SELECT `+productCols+` FROM products`+productWhere.sql()+` ORDER BY name, id LIMIT ? OFFSET ?`,
		append(productWhere.args, limit, offset)...)
	if err != nil {
		return err
	}

	stock, err := queryAll(s.db, func(rows *sql.Rows) (StockOut, error) {
		var item StockOut
		err := rows.Scan(&item.BranchID, &item.ProductID, &item.SKU, &item.ProductName, &item.Quantity, &item.ReorderLevel)
		item.LowStock = item.Quantity <= item.ReorderLevel
		return item, err
	}, `SELECT st.branch_id, pr.id, pr.sku, pr.name, st.quantity, pr.reorder_level
		FROM stock st JOIN products pr ON pr.id = st.product_id
		WHERE st.tenant_id = ? AND pr.tenant_id = ? AND st.branch_id = ? AND pr.is_active = 1
		ORDER BY pr.name, pr.id LIMIT ? OFFSET ?`,
		tenantIDFromRequest(r), tenantIDFromRequest(r), branchID, limit, offset)
	if err != nil {
		return err
	}

	return writeJSON(w, http.StatusOK, POSCatalogSnapshot{
		Branch: branch, Products: products, Stock: stock,
	})
}
