-- +goose Up
-- ADR 0008 added modules:read to the default "admin" role. SeedDefaultRoles
-- never overwrites an existing role, so tenants seeded before that change kept
-- an admin who could not see module policy. This brings them level with new
-- tenants.
--
-- Only an admin role still exactly equal to the old catalog entry is changed.
-- A tenant that customised its admin role made a decision this migration has
-- no business second-guessing; its owner grants modules:read if wanted.
-- modules:write is deliberately not backfilled: it is owner-only (ADR 0008 §5).
--
-- The literal is the JSON GORM's serializer writes for the old catalog entry.
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read"]',
    description = 'Manages webhooks, service accounts, and role assignments; reads module policy.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*"]';

-- +goose Down
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*"]',
    description = 'Manages webhooks, service accounts, and role assignments.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read"]';
