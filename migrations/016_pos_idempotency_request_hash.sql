-- Bind each idempotency key to the exact checkout request that created it.
-- Existing records keep an empty hash so legacy offline retries remain compatible.
ALTER TABLE sale_idempotency
  ADD COLUMN IF NOT EXISTS request_hash TEXT NOT NULL DEFAULT '';
