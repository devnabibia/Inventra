-- Scoped server-side POS access credentials issued only after a valid one-time handoff.
CREATE TABLE IF NOT EXISTS pos_access_tokens (
  token_hash TEXT PRIMARY KEY,
  user_id BIGINT NOT NULL,
  tenant_id BIGINT NOT NULL,
  branch_id BIGINT NOT NULL,
  audience TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  revoked_at BIGINT,
  created_at BIGINT NOT NULL,
  FOREIGN KEY (tenant_id, user_id)
    REFERENCES memberships(tenant_id, user_id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, branch_id)
    REFERENCES branches(tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pos_access_tokens_expiry
  ON pos_access_tokens(expires_at);
ALTER TABLE pos_access_tokens ENABLE ROW LEVEL SECURITY;
