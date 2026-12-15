-- Bind payment intents initiated from the embedded POS to the selected branch.
ALTER TABLE public.payment_intents
  ADD COLUMN IF NOT EXISTS branch_id BIGINT REFERENCES public.branches(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_fk_payment_intents_branch
  ON public.payment_intents(branch_id);
