-- 0039_connector_livemode_and_lockdown_ui.sql: bidirectional dg_test_/dg_live_ isolation on connectors (S14).

ALTER TABLE deedglass.connectors
  ADD COLUMN IF NOT EXISTS livemode boolean NOT NULL DEFAULT true;

REVOKE UPDATE ON deedglass.connectors FROM deedglass_app;
GRANT UPDATE (name, config, status, livemode, updated_at, deleted_at, description, config_hash, health, updated_by)
  ON deedglass.connectors TO deedglass_app;
