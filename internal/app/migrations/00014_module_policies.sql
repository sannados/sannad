-- +goose Up
-- Per-tenant module policy (ADR 0008). Rows are explicit decisions only: a
-- module with no row gets the deployment's declared ModulePolicy default.
-- Tenant-scoped through the isolation callback, like every module table; the
-- models are registered as scoped at bootstrap.
CREATE TABLE IF NOT EXISTS module_policies (
    tenant_id  TEXT NOT NULL,
    module_id  TEXT NOT NULL,
    -- Empty for a module-level entry; a hook ref key (name@version) for one
    -- subscription of that module.
    hook_key   TEXT NOT NULL DEFAULT '',
    enabled    BOOLEAN NOT NULL,
    updated_by TEXT NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, module_id, hook_key)
);

-- One row per committed change. The primary key is the concurrency guard: two
-- writers that read the same revision both insert the next, and the second
-- fails instead of committing a state validated against stale data.
CREATE TABLE IF NOT EXISTS module_policy_revisions (
    tenant_id  TEXT NOT NULL,
    revision   BIGINT NOT NULL,
    actor      TEXT NOT NULL,
    summary    TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, revision)
);

-- +goose Down
DROP TABLE IF EXISTS module_policy_revisions;
DROP TABLE IF EXISTS module_policies;
