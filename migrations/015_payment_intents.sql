-- Server-side payment attempts. Provider credentials remain in the backend environment.
CREATE TABLE IF NOT EXISTS payment_intents (
  id TEXT PRIMARY KEY,
  tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  provider TEXT NOT NULL CHECK (provider IN ('mpesa','card')),
  amount_cents BIGINT NOT NULL CHECK (amount_cents > 0),
  status TEXT NOT NULL CHECK (status IN ('pending','paid','failed')),
  phone TEXT,
  provider_request_id TEXT,
  provider_reference TEXT,
  checkout_url TEXT,
  sale_id BIGINT REFERENCES sales(id) ON DELETE SET NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_provider_request
  ON payment_intents(provider,provider_request_id) WHERE provider_request_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_payment_intents_tenant_created
  ON payment_intents(tenant_id,created_at);
ALTER TABLE payment_intents ENABLE ROW LEVEL SECURITY;

-- Prevent a provider receipt from being attached to multiple payment attempts.
CREATE UNIQUE INDEX IF NOT EXISTS idx_payment_provider_reference
  ON payment_intents(provider, provider_reference) WHERE provider_reference IS NOT NULL;
