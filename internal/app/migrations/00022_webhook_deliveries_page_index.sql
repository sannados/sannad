-- +goose Up
-- ListDeliveries pages an endpoint's deliveries newest first (ADR 0011). A
-- keyset page is fast only with an index on the tenant, the filter, the sort
-- key and the primary key.
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_endpoint_recent
    ON webhook_deliveries (tenant_id, endpoint_id, created_at, id);

-- +goose Down
DROP INDEX IF EXISTS idx_webhook_deliveries_endpoint_recent;
