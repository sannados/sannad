-- +goose Up
-- ADR 0009 gives the default "admin" role settings:read and settings:write:*
-- (write any module's settings; a tenant narrows it to specific module IDs).
-- Same rule as 00015: only an admin role still exactly equal to the previous
-- catalog entry is changed, so a tenant's customisation is left alone.
-- modules:write remains owner-only.
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*"]',
    description = 'Manages webhooks, service accounts, role assignments, and module settings; reads module policy.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read"]';

-- +goose Down
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read"]',
    description = 'Manages webhooks, service accounts, and role assignments; reads module policy.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*"]';
