-- Add an optional barcode to each product. Values are unique within a tenant (case-insensitive).
ALTER TABLE products ADD COLUMN IF NOT EXISTS barcode TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_products_tenant_barcode
  ON products (tenant_id, lower(barcode))
  WHERE barcode IS NOT NULL AND btrim(barcode) <> '';
