-- +goose Up
-- Tenant-defined custom field definitions (ADR 0010).
--
-- The values are not here: they live in the owning module's own row, in its
-- extensions column. custom_fields and custom_field_revisions are
-- tenant-scoped through the isolation callback; the models are registered as
-- scoped at bootstrap.
CREATE TABLE IF NOT EXISTS custom_fields (
    tenant_id        TEXT NOT NULL,
    module_id        TEXT NOT NULL,
    entity_type      TEXT NOT NULL,
    field_key        TEXT NOT NULL,
    type             TEXT NOT NULL,
    required         BOOLEAN NOT NULL DEFAULT FALSE,
    constraints_json TEXT NOT NULL DEFAULT '',
    -- LocalizedText maps, language tag to text.
    label_json       TEXT NOT NULL DEFAULT '',
    description_json TEXT NOT NULL DEFAULT '',
    personal_data    BOOLEAN NOT NULL,
    in_events        BOOLEAN NOT NULL DEFAULT TRUE,
    backfill_json    TEXT NOT NULL DEFAULT '',
    -- live, deleted or purging (ADR 0010 §4).
    state            TEXT NOT NULL,
    updated_by       TEXT NOT NULL,
    updated_at       TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, module_id, entity_type, field_key)
);

-- One row per committed definition change; the primary key is the
-- concurrency guard, as in module_settings_revisions.
CREATE TABLE IF NOT EXISTS custom_field_revisions (
    tenant_id   TEXT NOT NULL,
    module_id   TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    revision    BIGINT NOT NULL,
    actor       TEXT NOT NULL,
    created_at  TIMESTAMP NOT NULL,
    PRIMARY KEY (tenant_id, module_id, entity_type, revision)
);

-- +goose Down
DROP TABLE IF EXISTS custom_field_revisions;
DROP TABLE IF EXISTS custom_fields;
