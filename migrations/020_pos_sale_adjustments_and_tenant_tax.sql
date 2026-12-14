-- Server-owned tax policy for POS and all Inventra sales.
ALTER TABLE sales
  ADD COLUMN IF NOT EXISTS subtotal_cents BIGINT NOT NULL DEFAULT 0 CHECK (subtotal_cents >= 0),
  ADD COLUMN IF NOT EXISTS discount_cents BIGINT NOT NULL DEFAULT 0 CHECK (discount_cents >= 0),
  ADD COLUMN IF NOT EXISTS tax_cents BIGINT NOT NULL DEFAULT 0 CHECK (tax_cents >= 0);

CREATE TABLE IF NOT EXISTS tenant_tax_settings (
  tenant_id BIGINT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  tax_rate_bps BIGINT NOT NULL DEFAULT 0 CHECK (tax_rate_bps >= 0 AND tax_rate_bps <= 100000),
  updated_at TEXT NOT NULL
);
ALTER TABLE tenant_tax_settings ENABLE ROW LEVEL SECURITY;

-- Existing sales predate the adjustment columns; preserve their recorded gross total.
UPDATE sales SET subtotal_cents = total_cents
WHERE subtotal_cents = 0 AND discount_cents = 0 AND tax_cents = 0 AND total_cents > 0;
