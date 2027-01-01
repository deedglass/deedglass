-- 0034_scim_provisioning.sql: S08 (ADR-121) SCIM 2.0 provisioning, bearer tokens, groups schema
-- (used by S09), membership SCIM linkage, preauth_scim_token, owner guard alignment, and purge_org.

SET search_path = deedglass, pg_catalog;

CREATE DOMAIN deedglass.stk_id  AS text CHECK (VALUE ~ '^stk_[0-7][0-9a-hjkmnp-tv-z]{25}$');
CREATE DOMAIN deedglass.sgrp_id AS text CHECK (VALUE ~ '^sgrp_[0-7][0-9a-hjkmnp-tv-z]{25}$');

CREATE TABLE deedglass.scim_tokens (
  id deedglass.stk_id PRIMARY KEY,
  org_id deedglass.org_id NOT NULL REFERENCES deedglass.orgs (id),
  name text NOT NULL CHECK (pg_catalog.char_length(name) BETWEEN 1 AND 80 AND name !~ '[[:cntrl:]]'),
  prefix text NOT NULL CHECK (prefix ~ '^[0-9A-Za-z]{8}$'),
  token_hash bytea NOT NULL UNIQUE CHECK (pg_catalog.octet_length(token_hash) = 32),
  created_by text NOT NULL CHECK (pg_catalog.char_length(created_by) BETWEEN 1 AND 80),
  created_at timestamptz NOT NULL DEFAULT pg_catalog.now(),
  last_used_at timestamptz,
  revoked_at timestamptz,
  revoked_by text CHECK (revoked_by IS NULL OR pg_catalog.char_length(revoked_by) BETWEEN 1 AND 80),
  UNIQUE (org_id, id)
);
CREATE INDEX scim_tokens_org_list ON deedglass.scim_tokens (org_id, id DESC);

CREATE TABLE deedglass.scim_groups (
  id deedglass.sgrp_id PRIMARY KEY,
  org_id deedglass.org_id NOT NULL REFERENCES deedglass.orgs (id),
  external_id text CHECK (external_id IS NULL OR (pg_catalog.char_length(external_id) BETWEEN 1 AND 256 AND external_id !~ '[[:cntrl:]]')),
  slug text NOT NULL CHECK (pg_catalog.char_length(slug) BETWEEN 1 AND 128 AND slug !~ '[[:cntrl:]]'),
  display_name text NOT NULL CHECK (pg_catalog.char_length(display_name) BETWEEN 1 AND 256 AND display_name !~ '[[:cntrl:]]'),
  created_at timestamptz NOT NULL DEFAULT pg_catalog.now(),
  updated_at timestamptz NOT NULL DEFAULT pg_catalog.now(),
  UNIQUE (org_id, id),
  UNIQUE (org_id, slug)
);
CREATE UNIQUE INDEX scim_groups_external ON deedglass.scim_groups (org_id, external_id) WHERE external_id IS NOT NULL;
CREATE TRIGGER scim_groups_touch BEFORE UPDATE ON deedglass.scim_groups FOR EACH ROW EXECUTE FUNCTION deedglass.touch_updated_at();

CREATE TABLE deedglass.scim_group_members (
  org_id deedglass.org_id NOT NULL,
  group_id deedglass.sgrp_id NOT NULL,
  user_id deedglass.usr_id NOT NULL,
  PRIMARY KEY (org_id, group_id, user_id),
  FOREIGN KEY (org_id, group_id) REFERENCES deedglass.scim_groups (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, user_id) REFERENCES deedglass.memberships (org_id, user_id) ON DELETE CASCADE
);

ALTER TABLE deedglass.memberships
  ADD COLUMN scim_external_id text CHECK (scim_external_id IS NULL OR (pg_catalog.char_length(scim_external_id) BETWEEN 1 AND 256 AND scim_external_id !~ '[[:cntrl:]]')),
  ADD COLUMN scim_active boolean NOT NULL DEFAULT true;

CREATE UNIQUE INDEX memberships_org_scim_external
  ON deedglass.memberships (org_id, scim_external_id)
  WHERE scim_external_id IS NOT NULL;

-- Ensure deprovisioning the last active owner via scim_active = false triggers DG005.
DROP TRIGGER memberships_keep_owner ON deedglass.memberships;
CREATE OR REPLACE FUNCTION deedglass.memberships_keep_owner() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
  SET search_path = pg_catalog, pg_temp AS $fn$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM deedglass.memberships AS m
                 WHERE m.org_id = OLD.org_id AND m.role = 'owner' AND m.status = 'active' AND m.scim_active)
     AND EXISTS (SELECT 1 FROM deedglass.orgs AS o WHERE o.id = OLD.org_id) THEN
    RAISE EXCEPTION USING ERRCODE = 'DG005',
      MESSAGE = pg_catalog.format('deedglass: org %s must keep at least one active owner', OLD.org_id),
      HINT = 'Make another member an owner first, then change or remove this one.';
  END IF;
  RETURN NULL;
END $fn$;
REVOKE ALL ON FUNCTION deedglass.memberships_keep_owner() FROM PUBLIC;
CREATE CONSTRAINT TRIGGER memberships_keep_owner AFTER UPDATE OR DELETE ON deedglass.memberships
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (OLD.role = 'owner' AND OLD.status = 'active' AND OLD.scim_active)
  EXECUTE FUNCTION deedglass.memberships_keep_owner();

-- Row-level security & grants for the three new org tables.
ALTER TABLE deedglass.scim_tokens ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_isolation ON deedglass.scim_tokens FOR ALL TO deedglass_app
  USING      (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')))
  WITH CHECK (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')));
REVOKE ALL ON deedglass.scim_tokens FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON deedglass.scim_tokens TO deedglass_app;

ALTER TABLE deedglass.scim_groups ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_isolation ON deedglass.scim_groups FOR ALL TO deedglass_app
  USING      (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')))
  WITH CHECK (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')));
REVOKE ALL ON deedglass.scim_groups FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON deedglass.scim_groups TO deedglass_app;

ALTER TABLE deedglass.scim_group_members ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_isolation ON deedglass.scim_group_members FOR ALL TO deedglass_app
  USING      (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')))
  WITH CHECK (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')));
REVOKE ALL ON deedglass.scim_group_members FROM PUBLIC;
GRANT SELECT, INSERT, DELETE ON deedglass.scim_group_members TO deedglass_app;

-- Pre-auth functions: SCIM-deactivated memberships are invisible to email login and org switching,
-- and preauth_scim_token resolves a SHA-256 SCIM bearer hash across orgs without exposing rows.
CREATE OR REPLACE FUNCTION deedglass.preauth_user_by_email(p_email text)
  RETURNS TABLE (user_id text, user_status text, org_id text, org_name text, org_status text, role text,
                 membership_status text, last_used_at timestamptz, joined_at timestamptz, tokens_last_hour integer)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $fn$
  SELECT u.id, u.status, m.org_id, o.name, o.status, m.role, m.status, m.last_used_at, m.joined_at,
         (SELECT pg_catalog.count(*)::integer FROM deedglass.login_tokens AS t
          WHERE t.user_id = u.id AND t.created_at > pg_catalog.now() - interval '1 hour')
  FROM deedglass.users AS u
  LEFT JOIN deedglass.memberships AS m ON m.user_id = u.id AND m.status <> 'removed' AND m.scim_active
  LEFT JOIN deedglass.orgs AS o ON o.id = m.org_id
  WHERE u.email = p_email AND pg_catalog.length(p_email) BETWEEN 3 AND 254
$fn$;
REVOKE ALL ON FUNCTION deedglass.preauth_user_by_email(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.preauth_user_by_email(text) TO deedglass_app;

CREATE FUNCTION deedglass.preauth_scim_token(p_token_hash bytea)
  RETURNS TABLE (token_id text, org_id text, org_name text, org_status text, org_api_version text, revoked_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $fn$
  SELECT t.id, t.org_id, o.name, o.status, o.api_version, t.revoked_at
  FROM deedglass.scim_tokens AS t
  JOIN deedglass.orgs AS o ON o.id = t.org_id
  WHERE t.token_hash = p_token_hash AND pg_catalog.octet_length(p_token_hash) = 32
$fn$;
REVOKE ALL ON FUNCTION deedglass.preauth_scim_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.preauth_scim_token(bytea) TO deedglass_app;

-- purge_org (0029) also empties scim_group_members, scim_groups, and scim_tokens.
CREATE OR REPLACE FUNCTION deedglass.purge_org(p_org text, p_confirm text) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER
  SET search_path = pg_catalog, pg_temp AS $fn$
DECLARE
  v_slug  text;
  v_users text[];
  v_out   jsonb;
  v_gone  bigint;
BEGIN
  SELECT o.slug INTO v_slug FROM deedglass.orgs AS o WHERE o.id = p_org;
  IF v_slug IS NULL THEN
    RAISE EXCEPTION USING ERRCODE = 'DG007',
      MESSAGE = 'deedglass: purge_org found no org with that id',
      HINT = 'Copy the org id (org_…) from deedglass org list or the request, then run it again.';
  END IF;
  IF p_confirm IS DISTINCT FROM v_slug THEN
    RAISE EXCEPTION USING ERRCODE = 'DG007',
      MESSAGE = pg_catalog.format('deedglass: purge_org needs the org''s slug as its confirmation (%s); nothing was deleted', v_slug),
      HINT = 'Pass the slug exactly as the second argument.';
  END IF;
  SELECT pg_catalog.array_agg(DISTINCT m.user_id::text) INTO v_users FROM deedglass.memberships AS m WHERE m.org_id = p_org;
  PERFORM pg_catalog.set_config('deedglass.purging_org', p_org, true);

  WITH
    d36 AS (DELETE FROM deedglass.scim_group_members AS t WHERE t.org_id = p_org RETURNING 1),
    d37 AS (DELETE FROM deedglass.scim_groups AS t WHERE t.org_id = p_org RETURNING 1),
    d38 AS (DELETE FROM deedglass.scim_tokens AS t WHERE t.org_id = p_org RETURNING 1),
    d34 AS (DELETE FROM deedglass.observe_frames AS t WHERE t.org_id = p_org RETURNING 1),
    d35 AS (DELETE FROM deedglass.observe_sessions AS t WHERE t.org_id = p_org RETURNING 1),
    d01 AS (DELETE FROM deedglass.notification_messages AS t WHERE t.org_id = p_org RETURNING 1),
    d02 AS (DELETE FROM deedglass.webhook_deliveries AS t WHERE t.org_id = p_org RETURNING 1),
    d03 AS (DELETE FROM deedglass.webhooks AS t WHERE t.org_id = p_org RETURNING 1),
    d04 AS (DELETE FROM deedglass.witness_jobs AS t WHERE t.org_id = p_org RETURNING 1),
    d05 AS (DELETE FROM deedglass.undo_plans AS t WHERE t.org_id = p_org RETURNING 1),
    d06 AS (DELETE FROM deedglass.approval_votes AS t WHERE t.org_id = p_org RETURNING 1),
    d07 AS (DELETE FROM deedglass.approval_tokens AS t WHERE t.org_id = p_org RETURNING 1),
    d08 AS (DELETE FROM deedglass.approvals AS t WHERE t.org_id = p_org RETURNING 1),
    d09 AS (DELETE FROM deedglass.action_events AS t WHERE t.org_id = p_org RETURNING 1),
    d10 AS (DELETE FROM deedglass.deeds AS t WHERE t.org_id = p_org RETURNING 1),
    d11 AS (DELETE FROM deedglass.actions AS t WHERE t.org_id = p_org RETURNING 1),
    d12 AS (DELETE FROM deedglass.admin_events AS t WHERE t.org_id = p_org RETURNING 1),
    d13 AS (DELETE FROM deedglass.decoded_txs AS t WHERE t.org_id = p_org RETURNING 1),
    d14 AS (DELETE FROM deedglass.decoder_slots AS t WHERE t.org_id = p_org RETURNING 1),
    d15 AS (DELETE FROM deedglass.credentials AS t WHERE t.org_id = p_org RETURNING 1),
    d16 AS (DELETE FROM deedglass.connectors AS t WHERE t.org_id = p_org RETURNING 1),
    d17 AS (DELETE FROM deedglass.learn_runs AS t WHERE t.org_id = p_org RETURNING 1),
    d18 AS (DELETE FROM deedglass.anomalies AS t WHERE t.org_id = p_org RETURNING 1),
    d19 AS (DELETE FROM deedglass.suggestions AS t WHERE t.org_id = p_org RETURNING 1),
    d20 AS (DELETE FROM deedglass.replay_jobs AS t WHERE t.org_id = p_org RETURNING 1),
    d21 AS (DELETE FROM deedglass.policy_activations AS t WHERE t.org_id = p_org RETURNING 1),
    d22 AS (DELETE FROM deedglass.policy_versions AS t WHERE t.org_id = p_org RETURNING 1),
    d23 AS (DELETE FROM deedglass.policies AS t WHERE t.org_id = p_org RETURNING 1),
    d24 AS (DELETE FROM deedglass.usage_counters AS t WHERE t.org_id = p_org RETURNING 1),
    d25 AS (DELETE FROM deedglass.idempotency_keys AS t WHERE t.org_id = p_org RETURNING 1),
    d26 AS (DELETE FROM deedglass.intent_nonces AS t WHERE t.org_id = p_org RETURNING 1),
    d27 AS (DELETE FROM deedglass.api_keys AS t WHERE t.org_id = p_org RETURNING 1),
    d28 AS (DELETE FROM deedglass.agents AS t WHERE t.org_id = p_org RETURNING 1),
    d29 AS (DELETE FROM deedglass.login_tokens AS t WHERE t.org_id = p_org RETURNING 1),
    d30 AS (DELETE FROM deedglass.sessions AS t WHERE t.org_id = p_org RETURNING 1),
    d31 AS (DELETE FROM deedglass.memberships AS t WHERE t.org_id = p_org RETURNING 1),
    d32 AS (DELETE FROM deedglass.inbound_replay AS t WHERE t.org_id = p_org RETURNING 1),
    d33 AS (DELETE FROM deedglass.orgs AS t WHERE t.id = p_org RETURNING 1)
  SELECT pg_catalog.jsonb_build_object(
    'scim_group_members', (SELECT pg_catalog.count(*) FROM d36), 'scim_groups', (SELECT pg_catalog.count(*) FROM d37),
    'scim_tokens', (SELECT pg_catalog.count(*) FROM d38),
    'notification_messages', (SELECT pg_catalog.count(*) FROM d01), 'webhook_deliveries', (SELECT pg_catalog.count(*) FROM d02),
    'webhooks', (SELECT pg_catalog.count(*) FROM d03), 'witness_jobs', (SELECT pg_catalog.count(*) FROM d04),
    'undo_plans', (SELECT pg_catalog.count(*) FROM d05), 'approval_votes', (SELECT pg_catalog.count(*) FROM d06),
    'approval_tokens', (SELECT pg_catalog.count(*) FROM d07), 'approvals', (SELECT pg_catalog.count(*) FROM d08),
    'action_events', (SELECT pg_catalog.count(*) FROM d09), 'deeds', (SELECT pg_catalog.count(*) FROM d10),
    'actions', (SELECT pg_catalog.count(*) FROM d11), 'admin_events', (SELECT pg_catalog.count(*) FROM d12),
    'decoded_txs', (SELECT pg_catalog.count(*) FROM d13), 'decoder_slots', (SELECT pg_catalog.count(*) FROM d14),
    'credentials', (SELECT pg_catalog.count(*) FROM d15), 'connectors', (SELECT pg_catalog.count(*) FROM d16),
    'learn_runs', (SELECT pg_catalog.count(*) FROM d17), 'anomalies', (SELECT pg_catalog.count(*) FROM d18),
    'suggestions', (SELECT pg_catalog.count(*) FROM d19), 'replay_jobs', (SELECT pg_catalog.count(*) FROM d20),
    'policy_activations', (SELECT pg_catalog.count(*) FROM d21), 'policy_versions', (SELECT pg_catalog.count(*) FROM d22),
    'policies', (SELECT pg_catalog.count(*) FROM d23), 'usage_counters', (SELECT pg_catalog.count(*) FROM d24),
    'idempotency_keys', (SELECT pg_catalog.count(*) FROM d25), 'intent_nonces', (SELECT pg_catalog.count(*) FROM d26),
    'api_keys', (SELECT pg_catalog.count(*) FROM d27), 'agents', (SELECT pg_catalog.count(*) FROM d28),
    'login_tokens', (SELECT pg_catalog.count(*) FROM d29), 'sessions', (SELECT pg_catalog.count(*) FROM d30),
    'memberships', (SELECT pg_catalog.count(*) FROM d31), 'inbound_replay', (SELECT pg_catalog.count(*) FROM d32),
    'orgs', (SELECT pg_catalog.count(*) FROM d33),
    'observe_frames', (SELECT pg_catalog.count(*) FROM d34), 'observe_sessions', (SELECT pg_catalog.count(*) FROM d35))
  INTO v_out;

  WITH g AS (
    DELETE FROM deedglass.users AS u
     WHERE u.id::text = ANY (coalesce(v_users, ARRAY[]::text[]))
       AND NOT EXISTS (SELECT 1 FROM deedglass.memberships AS m WHERE m.user_id = u.id OR m.invited_by = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.sessions AS s WHERE s.user_id = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.login_tokens AS l WHERE l.user_id = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.agents AS a WHERE a.owner_user_id = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.approval_tokens AS t WHERE t.user_id = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.approval_votes AS v WHERE v.user_id = u.id)
       AND NOT EXISTS (SELECT 1 FROM deedglass.policy_versions AS p WHERE p.author_user_id = u.id)
    RETURNING 1)
  SELECT pg_catalog.count(*) INTO v_gone FROM g;

  PERFORM pg_catalog.set_config('deedglass.purging_org', '', true);
  RETURN v_out || pg_catalog.jsonb_build_object('users', v_gone, 'org', p_org, 'slug', v_slug);
END $fn$;
REVOKE ALL ON FUNCTION deedglass.purge_org(text, text) FROM PUBLIC;
