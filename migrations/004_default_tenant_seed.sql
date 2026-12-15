-- The API keeps legacy API-key traffic inside tenant ID 1.
-- Seed that tenant explicitly so the legacy compatibility path is valid on
-- fresh PostgreSQL installations, while preserving registered tenant IDs.
INSERT INTO tenants (id, name, slug)
VALUES (1, 'Default Business', 'default')
ON CONFLICT (id) DO NOTHING;

-- Keep the identity sequence ahead of the seeded ID.
SELECT setval(
  pg_get_serial_sequence('tenants', 'id'),
  GREATEST(COALESCE((SELECT MAX(id) FROM tenants), 1), 1),
  true
);
