# Epic SMART on FHIR (Checked L1)

Use the `epic` vendor profile (`profile: epic`) on the [FHIR connector](../connectors/fhir.md)
when connecting AI agents to Epic R4 APIs via SMART Backend Services. Because Epic runs on closed
managed storage with no external logical-decoding replication slot, Deedglass enforces a hard
**`checked_l1_max`** ceiling on this profile and refuses `witness.enabled: true`.

> [!NOTE]
> Verification scope: the `epic` profile, SMART assertion hardening, async `202 Accepted`
> handling, and vendor field normalization rules described here are verified against spec-shaped
> mock HTTP servers and SMART Backend Services fixtures in
> `internal/connector/fhir/profiles_test.go`, not against a live Epic production tenancy or under
> Epic endorsement.

## Recommended configuration

```yaml
type: fhir
config:
  base_url: https://fhir.example.org/api/FHIR/R4
  profile: epic
  fhir_version: R4
  auth:
    kind: smart_backend
    token_url: https://fhir.example.org/oauth2/token
    scopes:
      - system/Patient.rs
      - system/Observation.crus
      - system/DocumentReference.crus
  allowed_resource_types:
    - Patient
    - Observation
    - DocumentReference
  allowed_interactions: [read, vread, search, create, update]
  if_match: required
```

## SMART Backend Services key rules

Deedglass hardens `auth.kind: smart_backend` before credentials are encrypted and during token
exchange:

- **Upload-time key checks:** `PUT /v1/connectors/{id}/credentials` runs key validation before
  encrypting `private_jwk` in the vault, refusing malformed JSON, key sets with more than two keys,
  `HS*` symmetric secrets, `alg: none`, RSA keys below 2048 bits, and non-P-384 EC keys without
  echoing private key bytes.
- **Allowed algorithms:** Only `RS384` (RSA >= 2048-bit) and `ES384` (EC P-384) JWKs are accepted.
- **Assertion bounds and headers:** Client assertions include `kid` (when set on the JWK), a UUIDv4
  `jti`, and `exp` clamped to at most 5 minutes (`MaxTokenLife`).
- **Network egress:** Token requests (`token_url` and discovered `.well-known/smart-configuration`
  endpoints) pass through `connector/egress` checks (`https` required outside dev).

## L1 vendor normalization and protected elements

With `profile: epic`, the L1 read-back compares the version returned by `_history/<vid>` against the
resource sent by the agent:

- **Permitted vendor additions stripped before diffing:** rewritten top-level narrative (`text`),
  extra `meta.profile` / `meta.tag` / `meta.security` entries, server-resolved `Reference.display`
  fields, vendor `extension` / `modifierExtension` elements not sent by the caller, and server
  `contained` entries when omitted in the request.
- **Protected elements never normalized away:** `resourceType`, `code`, `medicationCodeableConcept`,
  `status`, `intent`, `identifier`, `subject`, `patient`, `requester`, and `payor`. Any drop or
  value change triggers `fhir_field_changed`.

## HTTP 202 async write responses

When an endpoint answers HTTP `202 Accepted`, Deedglass does not treat the write as verified:

- If `Content-Location` points to a same-origin status path, Deedglass makes one bounded read poll.
  Once a committed resource and version are returned, normal L1 field diffing runs.
- While the job remains pending (or returns no committed version), Deedglass records `async_pending`
  (`Gap`), classifying the L1 decision as `UNVERIFIABLE`.

## Related guides

- [FHIR connector reference](../connectors/fhir.md)
- [The healthcare-fhir pack](healthcare-fhir-pack.md)
- [Oracle Health and MEDITECH FHIR profiles](oracle-meditech-fhir.md)
