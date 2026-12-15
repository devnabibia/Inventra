-- Bind each bearer session to exactly one tenant membership.
-- Existing sessions are assigned to the user's earliest membership.
ALTER TABLE sessions ADD COLUMN tenant_id BIGINT;
UPDATE sessions se
SET tenant_id = (
  SELECT m.tenant_id FROM memberships m
  WHERE m.user_id = se.user_id
  ORDER BY m.id LIMIT 1
);
ALTER TABLE sessions ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE sessions
  ADD CONSTRAINT sessions_membership_tenant_fk
  FOREIGN KEY (tenant_id, user_id)
  REFERENCES memberships (tenant_id, user_id)
  ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_sessions_tenant_user
  ON sessions (tenant_id, user_id);
