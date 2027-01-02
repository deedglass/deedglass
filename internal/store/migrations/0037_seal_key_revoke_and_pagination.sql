-- 0037_seal_key_revoke_and_pagination.sql: S12 seal key revocation RPC for RLS-protected global
-- keys and descending cursor-pagination indexes on deedglass.api_keys.

CREATE FUNCTION deedglass.revoke_global_seal_key(
  p_id text,
  p_revoked_at timestamptz,
  p_reason text,
  p_allow_no_active boolean
)
RETURNS TABLE (
  already_revoked boolean,
  remaining_active integer,
  id text,
  alg text,
  public_key bytea,
  thumbprint text,
  status text,
  activated_at timestamptz,
  retired_at timestamptz,
  revoked_at timestamptz,
  created_at timestamptz
)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, deedglass AS $fn$
#variable_conflict use_column
DECLARE
  v_row deedglass.seal_keys%ROWTYPE;
  v_rem integer;
  v_eff timestamptz;
BEGIN
  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/global-seal-keys', 0));

  SELECT k.* INTO v_row
    FROM deedglass.seal_keys AS k
   WHERE k.org_id IS NULL AND k.id = p_id
     FOR UPDATE;
  IF NOT FOUND THEN
    RETURN;
  END IF;

  SELECT pg_catalog.count(*)::integer INTO v_rem
    FROM deedglass.seal_keys AS k
   WHERE k.org_id IS NULL
     AND k.alg = v_row.alg
     AND k.status = 'active'
     AND k.revoked_at IS NULL
     AND k.id <> p_id;

  IF v_row.status = 'revoked' OR v_row.revoked_at IS NOT NULL THEN
    RETURN QUERY SELECT
      true, v_rem,
      v_row.id::text, v_row.alg::text, v_row.public_key, v_row.thumbprint::text, v_row.status::text,
      v_row.activated_at, v_row.retired_at, v_row.revoked_at, v_row.created_at;
    RETURN;
  END IF;

  IF v_row.status = 'active' AND v_rem = 0 AND NOT COALESCE(p_allow_no_active, false) THEN
    RAISE EXCEPTION USING ERRCODE = 'DG009', MESSAGE = 'deedglass: cannot revoke sole active seal key without allow_no_active_key';
  END IF;

  v_eff := COALESCE(
    pg_catalog.date_trunc('milliseconds', p_revoked_at),
    pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp())
  );

  UPDATE deedglass.seal_keys AS k
     SET status = 'revoked',
         revoked_at = v_eff,
         revocation_reason = NULLIF(p_reason, '')
   WHERE k.org_id IS NULL AND k.id = p_id
   RETURNING k.* INTO v_row;

  PERFORM pg_catalog.pg_notify('deedglass_sealkeys', '');

  RETURN QUERY SELECT
    false, v_rem,
    v_row.id::text, v_row.alg::text, v_row.public_key, v_row.thumbprint::text, v_row.status::text,
    v_row.activated_at, v_row.retired_at, v_row.revoked_at, v_row.created_at;
END;
$fn$;
REVOKE ALL ON FUNCTION deedglass.revoke_global_seal_key(text, timestamptz, text, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.revoke_global_seal_key(text, timestamptz, text, boolean) TO deedglass_app;

-- Keyset cursor indexes for ORDER BY id DESC pagination across >100 agent/admin keys (S12).
CREATE INDEX api_keys_agent_id_desc
  ON deedglass.api_keys (org_id, agent_id, id DESC)
  WHERE agent_id IS NOT NULL;

CREATE INDEX api_keys_admin_id_desc
  ON deedglass.api_keys (org_id, id DESC)
  WHERE agent_id IS NULL;
