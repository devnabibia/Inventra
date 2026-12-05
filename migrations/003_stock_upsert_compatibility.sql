-- Preserve compatibility with the API's existing stock upsert conflict target.
-- Branch and product IDs are globally unique primary keys, so this constraint
-- does not weaken tenant isolation; composite tenant FKs still enforce ownership.
ALTER TABLE stock
  ADD CONSTRAINT stock_branch_product_key UNIQUE (branch_id, product_id);
