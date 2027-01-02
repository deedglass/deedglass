-- 0036_kms_kek_provider.sql: S11 external KMS/HSM KEK provider support (AWS KMS, HashiCorp
-- Vault Transit). Generalizes wrapped key/DEK length bounds (32..8192 bytes) and kek_id bounds
-- (1..256 chars without control chars) across credentials, webhooks, seal_keys, and org_crypto_secrets
-- while local Ring keeps strict 60-byte validation in Go.

DO $fn$
DECLARE
  r record;
BEGIN
  FOR r IN
    SELECT c.conrelid::regclass AS tbl, c.conname
    FROM pg_catalog.pg_constraint c
    JOIN pg_catalog.pg_namespace n ON n.oid = c.connamespace
    WHERE n.nspname = 'deedglass'
      AND c.contype = 'c'
      AND c.conrelid IN (
        'deedglass.credentials'::regclass,
        'deedglass.webhooks'::regclass,
        'deedglass.seal_keys'::regclass,
        'deedglass.org_crypto_secrets'::regclass
      )
      AND (
        pg_catalog.pg_get_constraintdef(c.oid) ~ 'kek_id'
        OR pg_catalog.pg_get_constraintdef(c.oid) ~ 'wrapped_dek'
        OR pg_catalog.pg_get_constraintdef(c.oid) ~ 'wrapped_private_key'
        OR pg_catalog.pg_get_constraintdef(c.oid) ~ 'phi_salt_wrapped'
      )
  LOOP
    EXECUTE pg_catalog.format('ALTER TABLE %s DROP CONSTRAINT %I', r.tbl, r.conname);
  END LOOP;
END $fn$;

ALTER TABLE deedglass.credentials
  ADD CONSTRAINT credentials_kek_id_check
    CHECK (pg_catalog.char_length(kek_id) BETWEEN 1 AND 256 AND kek_id !~ '[[:cntrl:]]'),
  ADD CONSTRAINT credentials_wrapped_dek_check
    CHECK (pg_catalog.octet_length(wrapped_dek) BETWEEN 32 AND 8192);

ALTER TABLE deedglass.webhooks
  ADD CONSTRAINT webhooks_kek_id_check
    CHECK (kek_id IS NULL OR (pg_catalog.char_length(kek_id) BETWEEN 1 AND 256 AND kek_id !~ '[[:cntrl:]]'));

ALTER TABLE deedglass.seal_keys
  ADD CONSTRAINT seal_keys_kek_id_check
    CHECK (kek_id IS NULL OR (pg_catalog.char_length(kek_id) BETWEEN 1 AND 256 AND kek_id !~ '[[:cntrl:]]')),
  ADD CONSTRAINT seal_keys_wrap_consistency CHECK (
    (wrapped_private_key IS NULL AND kek_id IS NULL) OR
    (wrapped_private_key IS NOT NULL AND kek_id IS NOT NULL AND pg_catalog.octet_length(wrapped_private_key) BETWEEN 32 AND 8192)
  );

ALTER TABLE deedglass.org_crypto_secrets
  ADD CONSTRAINT org_crypto_secrets_kek_id_check
    CHECK (pg_catalog.char_length(kek_id) BETWEEN 1 AND 256 AND kek_id !~ '[[:cntrl:]]'),
  ADD CONSTRAINT org_crypto_secrets_phi_salt_wrapped_check
    CHECK (pg_catalog.octet_length(phi_salt_wrapped) BETWEEN 32 AND 8192);
