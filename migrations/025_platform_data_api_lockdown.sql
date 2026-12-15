-- Lock platform administration and customer-support tables away from the public Supabase Data API.
-- Inventra accesses these tables through its server-side PostgreSQL connection.
-- No anon/authenticated policies are intended; access remains server-side only.
DO $$
DECLARE
  tbl TEXT;
  seq TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'platform_plans',
    'platform_subscriptions',
    'platform_announcements',
    'support_tickets',
    'platform_subscription_payments',
    'platform_tenant_status',
    'platform_security_events'
  ]
  LOOP
    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('REVOKE ALL PRIVILEGES ON TABLE public.%I FROM PUBLIC, anon, authenticated', tbl);
  END LOOP;

  FOREACH seq IN ARRAY ARRAY[
    'platform_announcements_id_seq',
    'platform_security_events_id_seq',
    'platform_subscriptions_id_seq',
    'support_tickets_id_seq'
  ]
  LOOP
    IF to_regclass('public.' || seq) IS NOT NULL THEN
      EXECUTE format('REVOKE ALL PRIVILEGES ON SEQUENCE public.%I FROM PUBLIC, anon, authenticated', seq);
    END IF;
  END LOOP;
END $$;
