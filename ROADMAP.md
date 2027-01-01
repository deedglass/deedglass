# Deedglass roadmap

This roadmap tracks verified shipped capabilities and active engineering milestones toward `v1.0.0` GA. **Now** reflects active in-flight stabilization, **Next** covers multi-tenant enterprise and custody foundations, and **Later** lists directional work beyond `v1.0.0`. Dates and uncontracted external schedules are intentionally omitted so priorities can adapt to maintainer verification and real-world operator feedback.

To upvote priorities or propose a connector, comment in [GitHub Discussions › Ideas](https://github.com/deedglass/deedglass/discussions/categories/ideas) or file a feature request.

## Shipped foundation (`v0.16.0`)

- **Core self-hosted runtime (`Apache-2.0` + `FSL-1.1-ALv2` `ee/`):** Single Go binary (`deedglass serve`), `npx deedglass` local desktop/browser app, `deedglass start` / `protect` / `health pilot`, Helm chart, OIDC/SAML SSO, and public multi-arch container (`ghcr.io/deedglass/deedglass:0.16.0`).
- **Pre-execution gate & witness verification:** CEL policy evaluation, Claimed (`L0`) / Checked (`L1`) / Proven (`L2` Postgres `pgoutput` WAL + Four-Russians bit-block diffing + HAPI FHIR 8.x / Medplum 5.x read-back), loopback Host/CSRF hardening (`port 4180`), `phimode` salted digests, Safe-Harbor telemetry (`ee/scribe-eval`), and OCSF / IHE BALP `AuditEvent` / Splunk CEF exports.
- **Healthcare controls & adversarial suite:** `82/82` attack suite cases passing, `CH-01..CH-84` clinical administrative safeguards, `healthcare-fhir`, `india-health` (NHCX), and `us-prior-auth` (`CMS-0057-F`) policy packs, and offline bundle verification across every historical release since `v0.1.0`.

## Now (`v0.17` stabilization & benchmark refresh)

- **Fresh live corpus scorecards:** Re-run `corpus-bench` (PostgreSQL L2) and `fhir-bench` (HAPI FHIR 8.x + Medplum 5.x L1/L2) on updated witness code and publish refreshed results in `corpus/results/latest.md` and `corpus/fhir/results/latest.md`.
- **Test coverage & chaos hardening:** Audit and lift package coverage toward `>= 80%` across Go, TypeScript/Python SDKs, and browser verification bundles, add fuzz/chaos checks, and close remaining CLI ergonomics items.
- **Versioning & support baseline:** Publish [`docs/VERSIONING.md`](docs/VERSIONING.md) alongside this roadmap (`#21`) and wire OpenSSF Scorecard (`8.4/10`) and Best Practices (`#18805`) tracking.

## Next (`v0.18-rc` -> `v1.0.0-rc1` enterprise & hospital readiness)

- **Identity, groups & break-glass governance:** SCIM 2.0 user/group provisioning, group-backed approver eligibility (`group:*`), four-eyes break-glass review workflows in the Console, and Console lockdown controls.
- **Enterprise key custody & revocation:** Per-org seal key isolation, envelope KEK integration for AWS KMS and HashiCorp Vault Transit, `deedglass keys revoke` (grace & emergency revocation modes), and Ed25519 + ML-DSA-65 throughput optimization.
- **HA multi-replica operations & mode separation:** Distributed PostgreSQL/Redis rate limiting and HA Helm chart (`>= 2` replicas) plus strict `dg_test_` vs. `dg_live_` connector/environment separation.
- **Healthcare interoperability depth & PQC parity:** Deeper Tier-1 EHR / ABDM FHIR read-back coverage, HL7 v2 intake pathway, full Python `v2` + `.tar.gz` browser verifier parity, offline RFC 3161 TSA & SCITT verification checks, and an expanded `150+` adversarial attack suite ahead of external security audit readiness and `/v1/` API freeze (`v1.0.0`).

## Later (directional, post-`v1.0.0`)

- **Additional change-feed targets:** Kafka source for Debezium witness streams and native MySQL / SQLite connectors (MySQL is verified offline via Debezium today).
- **Transport extensions:** A2A over gRPC and HTTP+JSON bindings alongside JSON-RPC.
- **Signed installers & packaging:** Notarized macOS and code-signed Windows binaries alongside a Homebrew tap.
- **Commercial LTS & optional managed control plane:** Dedicated `12`-month LTS release line once staffed for commercial support, and an optional hosted control plane while keeping the self-hosted `Apache-2.0` core first-class and PHI self-hosted.

## What we won't do

- **Hidden telemetry:** `deedglass scan`, `deedglass play`, and `deedglass serve` send nothing unless you explicitly configure an integration or webhook.
- **Clinical decision-making:** Deedglass stays non-SaMD administrative and data-integrity software. It checks tool calls against policies, human approvals, and storage state; it never diagnoses, scores clinical accuracy, or alters clinical notes.
- **Fabricated evidence or legal claims:** Missing storage evidence stays `Can't check` (`UNVERIFIABLE`), and we never claim that running Deedglass alone makes an organization meet a statute or standard.

## Contributing & limits

- What does not work yet and known constraints stay documented in [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md) and [`KNOWN_ISSUES.md`](KNOWN_ISSUES.md).
- Contributions follow [`CONTRIBUTING.md`](https://github.com/deedglass/deedglass/blob/main/CONTRIBUTING.md) (`git commit -s` DCO sign-off and green `make ci`), with beginner-friendly issues tagged [`good first issue`](https://github.com/deedglass/deedglass/labels/good%20first%20issue).
