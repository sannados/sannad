-- +goose Up
-- Typed per-tenant module settings (ADR 0009).
--
-- module_settings and module_settings_revisions are tenant-scoped through the
-- isolation callback; the models are registered as scoped at bootstrap.
-- scope is always '' today. It is in the primary key so org-unit scopes can be
-- added later as new rows, without migrating this table (ADR 0009 §3).
CREATE TABLE IF NOT EXISTS module_settings (
    tenant_id      TEXT NOT NULL,
    module_id      TEXT NOT NULL,
    scope          TEXT NOT NULL DEFAULT '',
    setting_key    TEXT NOT NULL,
    -- The JSON encoding of the value, validated against the module's
    -- declaration on write and re-validated on read.
    value_json     TEXT NOT NULL,
    schema_version INTEGER NOT NULL,
    updated_by     TEXT NOT NULL,
    updated_at     TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, module_id, scope, setting_key)
);

-- One row per committed write; the primary key is the concurrency guard, as in
-- module_policy_revisions.
CREATE TABLE IF NOT EXISTS module_settings_revisions (
    tenant_id  TEXT NOT NULL,
    module_id  TEXT NOT NULL,
    revision   BIGINT NOT NULL,
    actor      TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, module_id, revision)
);

-- A module's last-registered declaration, compared at registration to refuse
-- incompatible changes. Global: it describes code, not tenant data, so it has
-- no tenant column.
CREATE TABLE IF NOT EXISTS module_setting_schemas (
    module_id     TEXT NOT NULL,
    version       INTEGER NOT NULL,
    definitions   TEXT NOT NULL,
    registered_at TIMESTAMP NOT NULL,
    PRIMARY KEY (module_id)
);

-- +goose Down
DROP TABLE IF EXISTS module_setting_schemas;
DROP TABLE IF EXISTS module_settings_revisions;
DROP TABLE IF EXISTS module_settings;
