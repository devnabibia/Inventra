-- Inventra database hardening: enforce tenant-consistent relationships and deny direct Data API access.
ALTER TABLE branches ADD CONSTRAINT branches_tenant_id_id_key UNIQUE (tenant_id, id);
ALTER TABLE products ADD CONSTRAINT products_tenant_id_id_key UNIQUE (tenant_id, id);
ALTER TABLE sales ADD CONSTRAINT sales_tenant_id_id_key UNIQUE (tenant_id, id);

ALTER TABLE stock
  ADD CONSTRAINT stock_branch_same_tenant_fk
    FOREIGN KEY (tenant_id, branch_id) REFERENCES branches (tenant_id, id) ON DELETE CASCADE,
  ADD CONSTRAINT stock_product_same_tenant_fk
    FOREIGN KEY (tenant_id, product_id) REFERENCES products (tenant_id, id) ON DELETE CASCADE;

ALTER TABLE stock_movements
  ADD CONSTRAINT movements_branch_same_tenant_fk
    FOREIGN KEY (tenant_id, branch_id) REFERENCES branches (tenant_id, id) ON DELETE CASCADE,
  ADD CONSTRAINT movements_product_same_tenant_fk
    FOREIGN KEY (tenant_id, product_id) REFERENCES products (tenant_id, id) ON DELETE CASCADE;

ALTER TABLE sales
  ADD CONSTRAINT sales_branch_same_tenant_fk
    FOREIGN KEY (tenant_id, branch_id) REFERENCES branches (tenant_id, id) ON DELETE CASCADE;

ALTER TABLE sale_items
  ADD CONSTRAINT sale_items_sale_same_tenant_fk
    FOREIGN KEY (tenant_id, sale_id) REFERENCES sales (tenant_id, id) ON DELETE CASCADE,
  ADD CONSTRAINT sale_items_product_same_tenant_fk
    FOREIGN KEY (tenant_id, product_id) REFERENCES products (tenant_id, id) ON DELETE RESTRICT;

ALTER TABLE tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE users ENABLE ROW LEVEL SECURITY;
ALTER TABLE memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE branches ENABLE ROW LEVEL SECURITY;
ALTER TABLE products ENABLE ROW LEVEL SECURITY;
ALTER TABLE stock ENABLE ROW LEVEL SECURITY;
ALTER TABLE stock_movements ENABLE ROW LEVEL SECURITY;
ALTER TABLE sales ENABLE ROW LEVEL SECURITY;
ALTER TABLE sale_items ENABLE ROW LEVEL SECURITY;
