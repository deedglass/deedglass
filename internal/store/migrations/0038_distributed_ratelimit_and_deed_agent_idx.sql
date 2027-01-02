-- 0038_distributed_ratelimit_and_deed_agent_idx.sql: distributed auth rate limits and
-- functional index on deeds for per-agent ledger queries (S13).

-- Global pre-auth rate limit buckets (keyed strictly by HMAC/SHA-256 digests; zero raw IPs or emails).
CREATE TABLE deedglass.rate_limits (
  bucket_key text PRIMARY KEY CHECK (pg_catalog.length(bucket_key) BETWEEN 1 AND 256),
  window_start timestamptz NOT NULL,
  hits integer NOT NULL DEFAULT 0 CHECK (hits >= 0),
  tokens double precision NOT NULL DEFAULT 0,
  penalty_secs integer NOT NULL DEFAULT 0 CHECK (penalty_secs >= 0),
  blocked_until timestamptz,
  last_seen timestamptz NOT NULL DEFAULT pg_catalog.now()
);
CREATE INDEX rate_limits_prune_idx ON deedglass.rate_limits (last_seen);
ALTER TABLE deedglass.rate_limits ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON TABLE deedglass.rate_limits FROM PUBLIC;

-- Atomic token-bucket check/spend matching httpx.Limiter semantics.
CREATE FUNCTION deedglass.ratelimit_take(
  p_key text,
  p_burst integer,
  p_window_ms bigint,
  p_spend boolean,
  p_now timestamptz
)
RETURNS TABLE (allowed boolean, wait_ms bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $fn$
DECLARE
  v_rate double precision;
  v_tokens double precision;
  v_wait bigint;
  v_row deedglass.rate_limits%ROWTYPE;
BEGIN
  IF p_burst < 1 OR p_window_ms <= 0 OR pg_catalog.length(p_key) < 1 OR pg_catalog.length(p_key) > 256 THEN
    RAISE EXCEPTION USING ERRCODE = '22023', MESSAGE = 'deedglass: invalid ratelimit_take parameters';
  END IF;
  v_rate := p_burst::double precision / (p_window_ms::double precision / 1000.0);

  IF NOT p_spend THEN
    SELECT * INTO v_row FROM deedglass.rate_limits AS r WHERE r.bucket_key = p_key;
    IF NOT FOUND THEN
      RETURN QUERY SELECT true, 0::bigint;
      RETURN;
    END IF;
    v_tokens := LEAST(p_burst::double precision, v_row.tokens + GREATEST(0.0, EXTRACT(EPOCH FROM (p_now - v_row.window_start))) * v_rate);
    IF v_tokens < 1.0 THEN
      v_wait := GREATEST(1000::bigint, CEIL(((1.0 - v_tokens) / v_rate) * 1000.0)::bigint);
      RETURN QUERY SELECT false, v_wait;
      RETURN;
    END IF;
    RETURN QUERY SELECT true, 0::bigint;
    RETURN;
  END IF;

  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/rl/' || p_key, 0));
  SELECT * INTO v_row FROM deedglass.rate_limits AS r WHERE r.bucket_key = p_key FOR UPDATE;
  IF NOT FOUND THEN
    INSERT INTO deedglass.rate_limits (bucket_key, window_start, hits, tokens, penalty_secs, blocked_until, last_seen)
    VALUES (p_key, p_now, 1, (p_burst::double precision - 1.0), 0, NULL, p_now);
    RETURN QUERY SELECT true, 0::bigint;
    RETURN;
  END IF;

  v_tokens := LEAST(p_burst::double precision, v_row.tokens + GREATEST(0.0, EXTRACT(EPOCH FROM (p_now - v_row.window_start))) * v_rate);
  IF v_tokens < 1.0 THEN
    v_wait := GREATEST(1000::bigint, CEIL(((1.0 - v_tokens) / v_rate) * 1000.0)::bigint);
    PERFORM pg_catalog.pg_notify('deedglass_ratelimit', p_key || '|' || ((EXTRACT(EPOCH FROM p_now) * 1000.0)::bigint + v_wait)::text);
    RETURN QUERY SELECT false, v_wait;
    RETURN;
  END IF;

  UPDATE deedglass.rate_limits AS r
  SET window_start = p_now,
      hits = v_row.hits + 1,
      tokens = v_tokens - 1.0,
      last_seen = p_now
  WHERE r.bucket_key = p_key;
  RETURN QUERY SELECT true, 0::bigint;
END $fn$;

-- Fail-limiter read check for backoff lockouts.
CREATE FUNCTION deedglass.ratelimit_fail_check(p_key text, p_now timestamptz)
RETURNS TABLE (allowed boolean, wait_ms bigint)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $fn$
  SELECT
    CASE
      WHEN r.blocked_until IS NULL OR r.blocked_until <= p_now THEN true
      ELSE false
    END,
    CASE
      WHEN r.blocked_until IS NULL OR r.blocked_until <= p_now THEN 0::bigint
      ELSE GREATEST(1::bigint, CEIL(EXTRACT(EPOCH FROM (r.blocked_until - p_now)) * 1000.0)::bigint)
    END
  FROM (SELECT 1) AS one
  LEFT JOIN deedglass.rate_limits AS r ON r.bucket_key = p_key
$fn$;

-- Atomic escalating failure recorder + LISTEN/NOTIFY broadcast when lockout arms.
CREATE FUNCTION deedglass.ratelimit_fail_record(
  p_key text,
  p_limit integer,
  p_window_ms bigint,
  p_clean_reset_ms bigint,
  p_max_penalty_secs integer,
  p_now timestamptz
)
RETURNS TABLE (already_blocked boolean, wait_ms bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $fn$
DECLARE
  v_row deedglass.rate_limits%ROWTYPE;
  v_ws timestamptz;
  v_hits integer;
  v_pen integer;
  v_until timestamptz;
  v_win interval;
  v_clean interval;
BEGIN
  IF p_limit < 1 OR p_window_ms <= 0 OR p_clean_reset_ms <= 0 OR p_max_penalty_secs < 1 OR pg_catalog.length(p_key) < 1 OR pg_catalog.length(p_key) > 256 THEN
    RAISE EXCEPTION USING ERRCODE = '22023', MESSAGE = 'deedglass: invalid ratelimit_fail_record parameters';
  END IF;
  v_win := (p_window_ms::double precision / 1000.0) * interval '1 second';
  v_clean := (p_clean_reset_ms::double precision / 1000.0) * interval '1 second';

  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/rl/' || p_key, 0));
  SELECT * INTO v_row FROM deedglass.rate_limits AS r WHERE r.bucket_key = p_key FOR UPDATE;
  IF FOUND AND v_row.blocked_until IS NOT NULL AND v_row.blocked_until > p_now THEN
    RETURN QUERY SELECT true, GREATEST(1::bigint, CEIL(EXTRACT(EPOCH FROM (v_row.blocked_until - p_now)) * 1000.0)::bigint);
    RETURN;
  END IF;

  IF NOT FOUND OR (p_now - v_row.last_seen) >= v_clean THEN
    v_ws := p_now;
    v_hits := 1;
    v_pen := 0;
    v_until := NULL;
  ELSE
    IF (p_now - v_row.window_start) >= v_win THEN
      v_ws := p_now;
      v_hits := 1;
    ELSE
      v_ws := v_row.window_start;
      v_hits := v_row.hits + 1;
    END IF;
    v_pen := v_row.penalty_secs;
    v_until := NULL;
  END IF;

  IF v_hits >= p_limit THEN
    IF v_pen <= 0 THEN
      v_pen := 1;
    ELSE
      v_pen := LEAST(v_pen * 2, p_max_penalty_secs);
    END IF;
    v_until := p_now + (v_pen * interval '1 second');
    PERFORM pg_catalog.pg_notify('deedglass_ratelimit', p_key || '|' || ((EXTRACT(EPOCH FROM v_until) * 1000.0)::bigint)::text);
    INSERT INTO deedglass.rate_limits (bucket_key, window_start, hits, tokens, penalty_secs, blocked_until, last_seen)
    VALUES (p_key, v_ws, v_hits, 0, v_pen, v_until, p_now)
    ON CONFLICT (bucket_key) DO UPDATE SET
      window_start = EXCLUDED.window_start,
      hits = EXCLUDED.hits,
      penalty_secs = EXCLUDED.penalty_secs,
      blocked_until = EXCLUDED.blocked_until,
      last_seen = EXCLUDED.last_seen;
    RETURN QUERY SELECT false, (v_pen::bigint * 1000::bigint);
    RETURN;
  END IF;

  INSERT INTO deedglass.rate_limits (bucket_key, window_start, hits, tokens, penalty_secs, blocked_until, last_seen)
  VALUES (p_key, v_ws, v_hits, 0, v_pen, NULL, p_now)
  ON CONFLICT (bucket_key) DO UPDATE SET
    window_start = EXCLUDED.window_start,
    hits = EXCLUDED.hits,
    penalty_secs = EXCLUDED.penalty_secs,
    blocked_until = EXCLUDED.blocked_until,
    last_seen = EXCLUDED.last_seen;
  RETURN QUERY SELECT false, 0::bigint;
END $fn$;

CREATE FUNCTION deedglass.maint_prune_rate_limits(p_limit integer)
RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp AS $fn$
  WITH del AS (
    DELETE FROM deedglass.rate_limits AS r
    WHERE r.bucket_key IN (
      SELECT x.bucket_key FROM deedglass.rate_limits AS x
      WHERE x.last_seen < pg_catalog.now() - interval '1 day'
        AND (x.blocked_until IS NULL OR x.blocked_until < pg_catalog.now())
      ORDER BY x.last_seen
      LIMIT LEAST(GREATEST(p_limit, 0), 100000)
    )
    RETURNING 1
  )
  SELECT pg_catalog.count(*) FROM del
$fn$;

REVOKE ALL ON FUNCTION deedglass.ratelimit_take(text, integer, bigint, boolean, timestamptz),
  deedglass.ratelimit_fail_check(text, timestamptz),
  deedglass.ratelimit_fail_record(text, integer, bigint, bigint, integer, timestamptz),
  deedglass.maint_prune_rate_limits(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deedglass.ratelimit_take(text, integer, bigint, boolean, timestamptz),
  deedglass.ratelimit_fail_check(text, timestamptz),
  deedglass.ratelimit_fail_record(text, integer, bigint, bigint, integer, timestamptz),
  deedglass.maint_prune_rate_limits(integer) TO deedglass_app;

-- Per-agent stored column + index covering ListDeeds(OwnAgent) (LIMITATIONS.md).
-- Stored generated text column allows texteq (=) pushdown across deeds' RLS security barrier
-- (jsonb ->> is not leakproof, so an expression index cannot satisfy Index Cond as deedglass_app).
ALTER TABLE deedglass.deeds
  ADD COLUMN IF NOT EXISTS agent_id text GENERATED ALWAYS AS (body->'agent'->>'id') STORED;
CREATE INDEX IF NOT EXISTS deeds_org_agent_seq_idx
  ON deedglass.deeds (org_id, agent_id, seq DESC);
