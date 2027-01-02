-- 0035_org_seal_keys_and_phi_salt.sql: S10 per-org Ed25519/ML-DSA-65 seal keys,
-- per-org wrapped PHI digest salts (org_crypto_secrets), strict RLS on seal_keys,
-- SECURITY DEFINER global deployment key accessors, and purge_org cleanup.

ALTER TABLE deedglass.seal_keys
  ADD COLUMN org_id deedglass.org_id REFERENCES deedglass.orgs (id),
  ADD COLUMN wrapped_private_key bytea,
  ADD COLUMN kek_id text CHECK (kek_id IS NULL OR (pg_catalog.char_length(kek_id) BETWEEN 1 AND 128 AND kek_id !~ '[[:cntrl:]]')),
  ADD COLUMN key_version integer NOT NULL DEFAULT 1 CHECK (key_version >= 1),
  ADD CONSTRAINT seal_keys_wrap_consistency CHECK (
    (wrapped_private_key IS NULL AND kek_id IS NULL) OR
    (wrapped_private_key IS NOT NULL AND kek_id IS NOT NULL AND pg_catalog.octet_length(wrapped_private_key) BETWEEN 32 AND 512)
  );
CREATE INDEX seal_keys_org_idx ON deedglass.seal_keys (org_id, activated_at, id);

ALTER TABLE deedglass.seal_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_isolation ON deedglass.seal_keys FOR ALL TO deedglass_app
  USING      (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')))
  WITH CHECK (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')));

-- Enforce cross-tenant isolation on deeds.seal_key_id: a deed may reference either a global key
-- (org_id IS NULL) or a key owned by NEW.org_id, never another tenant's seal key.
CREATE FUNCTION deedglass.deeds_seal_key_scope_check() RETURNS trigger
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = deedglass, pg_catalog AS $fn$
DECLARE
  v_key_org deedglass.org_id;
BEGIN
  SELECT s.org_id INTO v_key_org FROM deedglass.seal_keys AS s WHERE s.id = NEW.seal_key_id;
  IF FOUND AND v_key_org IS NOT NULL AND v_key_org IS DISTINCT FROM NEW.org_id THEN
    RAISE EXCEPTION USING ERRCODE = 'DG008',
      MESSAGE = 'deedglass: deed seal_key_id belongs to another org',
      HINT = 'Use the org''s own active seal key or a deployment global seal key.';
  END IF;
  RETURN NEW;
END $fn$;
REVOKE ALL ON FUNCTION deedglass.deeds_seal_key_scope_check() FROM PUBLIC;
CREATE TRIGGER deeds_seal_key_scope BEFORE INSERT ON deedglass.deeds
  FOR EACH ROW EXECUTE FUNCTION deedglass.deeds_seal_key_scope_check();

-- Global (non-tenant) deployment keys remain readable via SECURITY DEFINER helpers so strict RLS
-- never leaks another org's keys while preserving global /.well-known/deedglass/keys.json and CLI modes.
CREATE FUNCTION deedglass.global_seal_keys()
  RETURNS TABLE (id deedglass.sk_id, alg text, public_key bytea, thumbprint deedglass.digest,
                 status text, activated_at timestamptz, retired_at timestamptz, revoked_at timestamptz, created_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = deedglass, pg_catalog AS $fn$
  SELECT s.id, s.alg, s.public_key, s.thumbprint, s.status, s.activated_at, s.retired_at, s.revoked_at, s.created_at
  FROM deedglass.seal_keys AS s
  WHERE s.org_id IS NULL
  ORDER BY s.activated_at, s.id
$fn$;
REVOKE ALL ON FUNCTION deedglass.global_seal_keys() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.global_seal_keys() TO deedglass_app;

CREATE FUNCTION deedglass.global_seal_key(p_id text)
  RETURNS TABLE (id deedglass.sk_id, alg text, public_key bytea, thumbprint deedglass.digest,
                 status text, activated_at timestamptz, retired_at timestamptz, revoked_at timestamptz, created_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = deedglass, pg_catalog AS $fn$
  SELECT s.id, s.alg, s.public_key, s.thumbprint, s.status, s.activated_at, s.retired_at, s.revoked_at, s.created_at
  FROM deedglass.seal_keys AS s
  WHERE s.org_id IS NULL AND s.id = p_id
$fn$;
REVOKE ALL ON FUNCTION deedglass.global_seal_key(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.global_seal_key(text) TO deedglass_app;

CREATE FUNCTION deedglass.register_global_seal_key(p_id text, p_alg text, p_pub bytea, p_thumb text)
  RETURNS TABLE (created boolean, id deedglass.sk_id, alg text, public_key bytea, thumbprint deedglass.digest,
                 status text, activated_at timestamptz, retired_at timestamptz, revoked_at timestamptz, created_at timestamptz)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = deedglass, pg_catalog AS $fn$
#variable_conflict use_column
DECLARE
  v_created boolean := false;
BEGIN
  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/seal-keys', 0));
  INSERT INTO deedglass.seal_keys (id, org_id, alg, public_key, thumbprint, activated_at)
  VALUES (p_id, NULL, p_alg, p_pub, p_thumb, pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp()))
  ON CONFLICT (id) DO NOTHING;
  v_created := FOUND;
  RETURN QUERY
    SELECT v_created, s.id, s.alg, s.public_key, s.thumbprint, s.status, s.activated_at, s.retired_at, s.revoked_at, s.created_at
    FROM deedglass.seal_keys AS s
    WHERE s.org_id IS NULL AND s.id = p_id;
END $fn$;
REVOKE ALL ON FUNCTION deedglass.register_global_seal_key(text, text, bytea, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.register_global_seal_key(text, text, bytea, text) TO deedglass_app;

CREATE FUNCTION deedglass.rotate_global_seal_key(p_id text, p_alg text, p_pub bytea, p_thumb text, p_overlap_ms bigint, p_delay_first boolean)
  RETURNS TABLE (is_new boolean, id deedglass.sk_id, alg text, public_key bytea, thumbprint deedglass.digest,
                 status text, activated_at timestamptz, retired_at timestamptz, revoked_at timestamptz, created_at timestamptz)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = deedglass, pg_catalog AS $fn$
#variable_conflict use_column
DECLARE
  v_retired_count integer := 0;
  v_delay_ms bigint := 0;
BEGIN
  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/seal-keys', 0));
  RETURN QUERY
    WITH r AS (
      UPDATE deedglass.seal_keys AS k
      SET status = 'retired',
          retired_at = pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp() + p_overlap_ms * interval '1 millisecond')
      WHERE k.org_id IS NULL AND k.status = 'active' AND k.id <> p_id AND k.alg = p_alg
      RETURNING k.id, k.alg, k.public_key, k.thumbprint, k.status, k.activated_at, k.retired_at, k.revoked_at, k.created_at
    )
    SELECT false, r.id, r.alg, r.public_key, r.thumbprint, r.status, r.activated_at, r.retired_at, r.revoked_at, r.created_at FROM r;

  SELECT pg_catalog.count(*)::integer INTO v_retired_count
  FROM deedglass.seal_keys AS k
  WHERE k.org_id IS NULL AND k.status = 'retired' AND k.id <> p_id AND k.alg = p_alg
    AND k.retired_at >= pg_catalog.clock_timestamp();

  IF p_delay_first AND v_retired_count = 0 THEN
    v_delay_ms := p_overlap_ms;
  END IF;

  INSERT INTO deedglass.seal_keys (id, org_id, alg, public_key, thumbprint, activated_at)
  VALUES (p_id, NULL, p_alg, p_pub, p_thumb,
          pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp() + v_delay_ms * interval '1 millisecond'));

  RETURN QUERY
    SELECT true, s.id, s.alg, s.public_key, s.thumbprint, s.status, s.activated_at, s.retired_at, s.revoked_at, s.created_at
    FROM deedglass.seal_keys AS s WHERE s.org_id IS NULL AND s.id = p_id;
END $fn$;
REVOKE ALL ON FUNCTION deedglass.rotate_global_seal_key(text, text, bytea, text, bigint, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.rotate_global_seal_key(text, text, bytea, text, bigint, boolean) TO deedglass_app;

-- Per-org wrapped cryptographic secrets (PHI digest salt; encrypted under KEK with AAD bound to org_id).
CREATE TABLE deedglass.org_crypto_secrets (
  org_id           deedglass.org_id PRIMARY KEY REFERENCES deedglass.orgs (id),
  phi_salt_wrapped bytea NOT NULL CHECK (pg_catalog.octet_length(phi_salt_wrapped) BETWEEN 32 AND 512),
  kek_id           text NOT NULL CHECK (pg_catalog.char_length(kek_id) BETWEEN 1 AND 128 AND kek_id !~ '[[:cntrl:]]'),
  key_version      integer NOT NULL DEFAULT 1 CHECK (key_version >= 1),
  created_at       timestamptz NOT NULL DEFAULT pg_catalog.now(),
  updated_at       timestamptz NOT NULL DEFAULT pg_catalog.now()
);
CREATE TRIGGER org_crypto_secrets_touch BEFORE UPDATE ON deedglass.org_crypto_secrets
  FOR EACH ROW EXECUTE FUNCTION deedglass.touch_updated_at();

ALTER TABLE deedglass.org_crypto_secrets ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_isolation ON deedglass.org_crypto_secrets FOR ALL TO deedglass_app
  USING      (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')))
  WITH CHECK (org_id = (SELECT NULLIF(pg_catalog.current_setting('deedglass.org_id', true), '')));
REVOKE ALL ON deedglass.org_crypto_secrets FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON deedglass.org_crypto_secrets TO deedglass_app;

-- purge_org (0034) also removes org_crypto_secrets and org-owned seal_keys after deeds are purged.
CREATE OR REPLACE FUNCTION deedglass.purge_org(p_org text, p_confirm text) RETURNS jsonb LANGUAGE plpgsql SECURITY DEFINER
  SET search_path = pg_catalog, pg_temp AS $fn$
DECLARE
  v_slug  text;
  v_users text[];
  v_out   jsonb;
  v_sk    bigint := 0;
  v_orgs  bigint := 0;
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
    d39 AS (DELETE FROM deedglass.org_crypto_secrets AS t WHERE t.org_id = p_org RETURNING 1),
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
    d32 AS (DELETE FROM deedglass.inbound_replay AS t WHERE t.org_id = p_org RETURNING 1)
  SELECT pg_catalog.jsonb_build_object(
    'scim_group_members', (SELECT pg_catalog.count(*) FROM d36), 'scim_groups', (SELECT pg_catalog.count(*) FROM d37),
    'scim_tokens', (SELECT pg_catalog.count(*) FROM d38), 'org_crypto_secrets', (SELECT pg_catalog.count(*) FROM d39),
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
    'observe_frames', (SELECT pg_catalog.count(*) FROM d34), 'observe_sessions', (SELECT pg_catalog.count(*) FROM d35))
  INTO v_out;

  DELETE FROM deedglass.seal_keys AS s WHERE s.org_id = p_org;
  GET DIAGNOSTICS v_sk = ROW_COUNT;

  DELETE FROM deedglass.orgs AS o WHERE o.id = p_org;
  GET DIAGNOSTICS v_orgs = ROW_COUNT;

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
  RETURN v_out || pg_catalog.jsonb_build_object('orgs', v_orgs, 'seal_keys', v_sk, 'users', v_gone, 'org', p_org, 'slug', v_slug);
END $fn$;
REVOKE ALL ON FUNCTION deedglass.purge_org(text, text) FROM PUBLIC;
