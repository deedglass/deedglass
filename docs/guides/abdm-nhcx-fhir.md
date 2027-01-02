# ABDM and NHCX FHIR gateway profile

Configure `profile: abdm` with an optional Health Information Exchange Consent Manager identifier
(`cm_id`) on the [FHIR connector](../connectors/fhir.md) alongside the `india-health` policy pack
([India: ABDM and NHCX](../healthcare/INDIA.md)).

> [!NOTE]
> Verification scope: `profile: abdm`, `X-CM-ID` outbound header injection, hashed consent artefact
> enrichment, and `india-health` policy evaluation are verified against spec-shaped mock HTTP servers
> and bundled unit cases (`internal/connector/fhir/profiles_test.go`, `india-health.cases.yaml`), not
> against live NHA / ABDM / NHCX production gateways.

## Configuration

Like managed commercial EHRs, ABDM gateway deployments enforce **`checked_l1_max`** (L1 read-back,
refusing `witness.enabled: true` Postgres WAL replication).

```yaml
type: fhir
config:
  base_url: https://abdm-fhir.example.in/r4
  profile: abdm
  cm_id: sbx
  fhir_version: R4
  auth:
    kind: bearer
  allowed_resource_types:
    - Bundle
    - Composition
    - Consent
    - Observation
    - Condition
  allowed_interactions: [read, search, create, update]
```

## Outbound X-CM-ID and zero-PHI consent digests

- **Gateway header:** When `cm_id` is configured, every outbound FHIR request includes
  `X-CM-ID: <cm_id>`, and policy enrichment populates `request.fhir.abdm_cm_id`.
- **SHA-256 consent metadata:** During `Enrich`, Deedglass inspects ABDM consent tags
  (`https://abdm.gov.in/fhir/...`), consent extensions, or `Consent` resources and exports only:
  - `request.fhir.consent_artefact_present` (`bool`)
  - `request.fhir.consent_artefact_digest` (`"sha256:..."`)
- Raw consent artefact identifiers and clinical text never enter `request.fhir` or policy traces.

## Policy gating in india-health

When an org runs `india-health` (`deedglass policy install india-health`), rule
`abdm-consent-artefact-required` checks ABDM gateway writes (`request.fhir.abdm_cm_id != ""` and
`request.fhir.record != ""`). If `!request.fhir.consent_artefact_present`, the write requires
clinician approval before execution instead of passing under draft rules.

## Boundary note

Deedglass checks local FHIR request structure, outbound `X-CM-ID` headers, and non-empty SHA-256
consent artefact metadata digests before writing to your FHIR server. Live cryptographic consent
verification against the ABDM Health Information Exchange Consent Manager API remains outside
Deedglass.

## Related guides

- [India: ABDM and NHCX](../healthcare/INDIA.md)
- [FHIR connector reference](../connectors/fhir.md)
- [Epic SMART on FHIR](epic-smart-fhir.md)
