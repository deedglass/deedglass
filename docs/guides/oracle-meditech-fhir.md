# Oracle Health and MEDITECH FHIR profiles

Configure `profile: oracle_health` (Oracle Health / Millennium R4) or `profile: meditech` (MEDITECH
Expanse R4) on the [FHIR connector](../connectors/fhir.md) to govern agent calls with SMART Backend
Services, L1 read-back normalization, and explicit closed-DB boundaries.

> [!NOTE]
> Verification scope: `oracle_health` and `meditech` profile behaviors, SMART assertion checks, and
> HTTP `202 Accepted` async job handling are verified against spec-shaped mock HTTP servers in
> `internal/connector/fhir/profiles_test.go`, not against live vendor sandboxes or under vendor
> endorsement.

## Configuration

Both vendor profiles enforce **`checked_l1_max`** (refusing `witness.enabled: true` because managed
hosted EHR databases do not expose Postgres WAL replication to external consumers).

```yaml
type: fhir
config:
  base_url: https://fhir-ehr.example.org/r4
  profile: oracle_health # or meditech
  fhir_version: R4
  auth:
    kind: smart_backend
    token_url: https://authorization.example.org/tenants/example/oauth2/token
  allowed_resource_types:
    - Patient
    - Observation
    - Condition
    - DocumentReference
  allowed_interactions: [read, vread, search, history, create, update, patch]
  if_match: when_known
```

## SMART assertions and credentials

- Use `RS384` (RSA >= 2048 bits) or `ES384` (EC P-384) JWKs in `private_jwk`; keys are checked at
  upload time (`PUT /v1/connectors/{id}/credentials`) before encryption in the vault.
- Symmetric algorithms (`HS256`/`HS384`/`HS512`) and `alg: none` are rejected without echoing key
  material.
- Each signed assertion uses a UUIDv4 `jti`, preserves JWK `kid` when supplied, clamps `exp` to at
  most 5 minutes, and enforces `connector/egress` network rules on the token endpoint.

## Read-back normalization and 202 async writes

- **Vendor enrichment tolerance:** server-rewritten `text` narratives, appended `meta.*` tags or
  profiles, resolved `Reference.display` strings, server `extension` entries, and server-added
  `contained` entries (when omitted on write) do not cause false L1 drift alerts.
- **Strict clinical and billing keys:** `resourceType`, `code`, `medicationCodeableConcept`,
  `status`, `intent`, `identifier`, `subject`, `patient`, `requester`, and `payor` remain strictly
  compared.
- **MEDITECH / async 202 flows:** an HTTP `202 Accepted` response triggers at most one bounded
  same-origin poll of `Content-Location`. If no committed version is returned yet, the Witness marks
  the action `UNVERIFIABLE` (`async_pending`), never `VERIFIED`.

## Related guides

- [FHIR connector reference](../connectors/fhir.md)
- [Epic SMART on FHIR](epic-smart-fhir.md)
- [ABDM and NHCX FHIR gateway profile](abdm-nhcx-fhir.md)
