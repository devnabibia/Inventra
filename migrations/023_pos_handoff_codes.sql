-- One-time, tenant- and branch-bound authorization codes for the Point of Sale.
-- Codes are random high-entropy values; only SHA-256 hashes are stored.
CREATE TABLE IF NOT EXISTS pos_handoff_codes (
  code_hash TEXT PRIMARY KEY,
  user_id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  branch_id BIGINT NOT NULL,
  audience TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  consumed_at BIGINT,
  created_at BIGINT NOT NULL,
  FOREIGN KEY (tenant_id, user_id)
    REFERENCES memberships(tenant_id, user_id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, branch_id)
    REFERENCES branches(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pos_handoff_expiry
  ON pos_handoff_codes(expires_at);
CREATE INDEX IF NOT EXISTS idx_pos_handoff_user
  ON pos_handoff_codes(tenant_id, user_id, branch_id);
ALTER TABLE pos_handoff_codes ENABLE ROW LEVEL SECURITY;
