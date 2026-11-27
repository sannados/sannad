-- +goose Up
-- ADR 0010 gives the default "admin" role customfields:read and
-- customfields:write:* (define fields on any module's entity types; a tenant
-- narrows it to specific module IDs). Same rule as 00015 and 00019: only an
-- admin role still exactly equal to the previous catalog entry is changed, so
-- a tenant's customisation is left alone.
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*","customfields:read","customfields:write:*"]',
    description = 'Manages webhooks, service accounts, role assignments, module settings, and custom fields; reads module policy.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*"]';

-- +goose Down
UPDATE role_definitions
SET permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*"]',
    description = 'Manages webhooks, service accounts, role assignments, and module settings; reads module policy.'
WHERE name = 'admin'
  AND permissions = '["webhooks:*","service_accounts:*","roles:*","modules:read","settings:read","settings:write:*","customfields:read","customfields:write:*"]';
