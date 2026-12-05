-- Keep the currently deployed API compatible during a rolling deployment.
-- Older application instances omit tenant_id on session inserts; bind those
-- sessions to the user's earliest membership, matching the legacy login choice.
CREATE OR REPLACE FUNCTION public.fill_session_tenant_id()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  IF NEW.tenant_id IS NULL THEN
    SELECT m.tenant_id INTO NEW.tenant_id
    FROM public.memberships m
    WHERE m.user_id = NEW.user_id
    ORDER BY m.id
    LIMIT 1;
  END IF;
  IF NEW.tenant_id IS NULL THEN
    RAISE EXCEPTION 'cannot create a session without a business membership';
  END IF;
  RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION public.fill_session_tenant_id() FROM PUBLIC;
DROP TRIGGER IF EXISTS sessions_fill_tenant_id ON public.sessions;
CREATE TRIGGER sessions_fill_tenant_id
BEFORE INSERT ON public.sessions
FOR EACH ROW
EXECUTE FUNCTION public.fill_session_tenant_id();
