# Versioning and support policy

This page explains how Deedglass numbers releases, how long each release line receives bug and security fixes, and how much notice you get before a stable surface changes or is removed. It describes our engineering practice and targets; it is not a commercial SLA or legal contract.

## 1. Versioning model

Deedglass follows [Semantic Versioning 2.0.0](https://semver.org/spec/v2.0.0.html): `MAJOR.MINOR.PATCH`.

- **Patch (`0.16.1`, `1.0.1`):** Bug and security fixes only. No new CLI flags, no behaviour changes outside the fix, and no data-rewriting migrations.
- **Minor (`0.17.0`, `1.1.0`):** Additive features and improvements. Before `1.0.0`, a minor release may adjust or remove unstabilized items, always documented under **Changed** or **Removed** in [`CHANGELOG.md`](../CHANGELOG.md) with upgrade steps.
- **Major (`1.0.0`, `2.0.0`):** Starting at `1.0.0`, breaking changes ship only in a new major release.

**Pre-1.0 compatibility (`0.16.0` -> `1.0.0`):** While `0.y.z` is still pre-`1.0`, we already apply the §2 stability rules below so integrations built today do not break silently.

One version tag covers every release artifact: the `deedglass` CLI/server binary, container image (`ghcr.io/deedglass/deedglass`), npm packages (`deedglass`, `@deedglass/sdk`, platform packages), Python SDK (`deedglass`), and MCP Registry entry. Pre-release candidates (`X.Y.Z-rc.N`) publish to npm under the `next` tag rather than `latest`.

## 2. Stability surface matrix

### Protected surfaces (already held across `0.16+` and frozen in `1.y.z`)

Breaking changes to any surface below require the §4 deprecation process after `1.0.0` (`>= 6 months` notice before a `2.0.0` removal) and at least one minor release notice (`>= 30 days`) before `1.0.0`:

| Surface | Compatibility rule | Reference |
|---|---|---|
| **Sealed records (`AAP-H`)** | Existing records stay verifiable offline with the public key alone; every release tests all prior bundles (`testdata/release-bundles/`, the "2046 test") | [`deedglass verify`](VERIFYING_DEEDS.md) |
| **HTTP API (`/v1/*`)** | Date-versioned via `Deedglass-Version` (`2026-10-01`); fields and endpoints are added only, never removed or retyped under a pinned version; error `code` values keep their meaning | [`docs/api/versions.md`](api/versions.md) |
| **Check Levels (`L0`/`L1`/`L2`)** | Claimed (`L0`), Checked (`L1`), and Proven (`L2`) preserve their evidence semantics; missing evidence remains `Can't check` (`UNVERIFIABLE`) | [`LIMITATIONS.md`](LIMITATIONS.md) |
| **SQL migrations** | Forward-only (`0001..N`) executed by `deedglass migrate`; applied migration files are never edited retroactively | [`DATABASE_SETUP.md`](DATABASE_SETUP.md) |
| **Policy files & packs** | Valid policies compiling on minor `N` keep compiling on `N+1` or report explicit diagnostics via `deedglass policy lint` | [`POLICY_LANGUAGE.md`](POLICY_LANGUAGE.md) |
| **CLI exit codes & `--json`** | Exit codes (`0`, `1`, `2`, `3`) and documented `--json` object keys stay stable; new keys are additive | [`CLI.md`](CLI.md) |

### Evolvable surfaces

Human-readable terminal prose, table column widths, diagnostic phrasing, structured log line text, and flags/commands documented as `[Experimental]` may change between minor releases. Scripts and automation should branch on `--json` keys, exit codes, and API `code` values rather than terminal wording.

## 3. Support & security fix windows

Deedglass is currently maintained as an open-core project (`Apache-2.0` / `MIT` core and SDKs; `FSL-1.1-ALv2` enterprise control plane in `ee/`). Community support and security patches are provided on the schedule below without paid 24/7 SLAs until commercial support agreements exist:

| Release line | Bug fixes | Security fixes | Notes |
|---|---|---|---|
| **Current minor (`0.16.x`, pre-`1.0`)** | Yes | Yes (`<= 30` days target for high severity) | Best-effort single-maintainer response; see [`SECURITY.md`](https://github.com/deedglass/deedglass/blob/main/SECURITY.md) |
| **Post-`1.0` active minor (`1.y.x`)** | Yes | Yes | Ongoing patches for current `1.y` line |
| **Post-`1.0` prior minor (`1.(y-1).x`)** | Critical regressions only | **6 months** after `1.y.0` ships | High/critical advisories backported ([severity rubric](SECURITY_REVIEW_2026-10.md)) |
| **Commercial LTS line** | — | — | Not offered before staffed contracts; when launched, `12 months` security window |

Security fixes ship as patch releases with signed `checksums.txt`, SPDX SBOMs, keyless cosign attestations, npm provenance, and GitHub security advisories.

## 4. Supported platforms & dependencies

Verified against CI and release workflows for `v0.16.0`:

| Dependency / Runtime | Supported versions | Policy |
|---|---|---|
| **Go (build from source)** | `1.27.5` (`go.mod`) | Tracks upstream Go security releases |
| **PostgreSQL** (control plane & L2 WAL target) | `16`, `17`, `18` | Tested in nightly CI matrix (`16.15`, `17.11`, `18.6`). Follows upstream 5-year lifecycle ([postgresql.org/support/versioning](https://www.postgresql.org/support/versioning/)); PostgreSQL 16 upstream EOL is **November 2028**, and no major version drops before upstream EOL with 1 minor advance notice |
| **FHIR R4 servers (Proven L2)** | `HAPI FHIR JPA 8.x`, `Medplum 5.x` | Proven L2 read-back + Postgres WAL verified in CI; other FHIR R4 servers reach Checked (`L1`) only |
| **MySQL (offline WAL witness)** | `MySQL 8.4` via Debezium Server `3.3` | Tested offline via `deedglass witness debezium` |
| **Container image** | `ghcr.io/deedglass/deedglass` (`linux/amd64`, `linux/arm64`) | Public multi-arch image on GHCR including Console and `ee/` |
| **Release binaries** | Linux `amd64`/`arm64`, macOS `amd64`/`arm64`, Windows `amd64` | npm (`deedglass`), [`scripts/install.sh`](INSTALL.md), and GitHub Release tarballs (macOS/Windows binaries are not yet notarized/code-signed) |
| **Node.js** (`deedglass` npm / `@deedglass/sdk`) | `>= 22.12` (`22`, `24`, `26` tested) | `sdk/typescript/package.json` `engines` |
| **Python SDK** (`deedglass`) | Python `>= 3.10` (`3.10`–`3.14`) | `sdk/python/pyproject.toml` |

## 5. Upgrade & deprecation mechanics

When a §2 surface, CLI flag, config key (`internal/config/keys.go`), or HTTP field is scheduled for removal:

1. **Announce:** Listed under **Deprecated** in [`CHANGELOG.md`](../CHANGELOG.md) with the replacement path.
2. **Runtime signal:** Invocations emit a `Warning:` diagnostic (CLI/logs) or HTTP `Deprecation` header pointing to the replacement.
3. **Wait window:** At least **1 minor release and 30 days** before `1.0.0`, and **>= 6 months** (removed only in a major `X.0.0` release) after `1.0.0`.

*Exception:* If an active vulnerability makes retaining a behaviour unsafe, a patch or minor release removes or restricts it immediately under **Security** in the changelog with mitigation notes.

## 6. Release cadence & notifications

- **Cadence:** Stabilization minors (`0.16 -> 0.17 -> 0.18-rc -> 1.0.0`) ship continuously as milestones land; post-`1.0.0` minors target a predictable **4–6 week** cadence with patch releases as needed.
- **Follow updates:** Watch [`CHANGELOG.md`](../CHANGELOG.md), GitHub Releases, GitHub Security Advisories, or run `deedglass version --check`.
- **Target roadmap:** See [`ROADMAP.md`](../ROADMAP.md) for upcoming engineering milestones.
