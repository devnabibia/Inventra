-- A SKU may be reused for distinct named products within the same tenant.
-- The same SKU + product name remains unique (case-insensitive).
ALTER TABLE products
  DROP CONSTRAINT IF EXISTS products_tenant_id_sku_key;

CREATE UNIQUE INDEX IF NOT EXISTS idx_products_tenant_sku_name
  ON products (tenant_id, sku, lower(name));
