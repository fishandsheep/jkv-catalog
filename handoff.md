# jkv-catalog — Orchestrator Handoff

> Last updated: 2026-12-09 by the incoming orchestrator. This file is the single
> source of truth for project state, decisions, and remaining work. Update it at
> the end of every work session.

## 1. What this project is

`jkv-catalog` is the **signed version catalog** for [jkv](https://github.com/fishandsheep/jkv)
(“Java Kit Version”), a China-network-friendly, cross-platform version manager for the
JVM ecosystem (Java, Maven, Gradle, Ant, Groovy, JMeter, Tomcat, Spring Boot CLI).

- This repo **does not** distribute tool binaries. It publishes review-gated metadata:
  version, platform, HTTPS URL, archive type, optional SHA-256, revocations.
- Clients (`jkv` v0.0.3+) download a **signed `latest.json`** pointer, then a
  **signed, immutable Snapshot** (`catalog-v1-NNNNNN/catalog-v1.json`), verify Ed25519
  signatures + SHA-256 binding, enforce **sequence anti-rollback**, and cache locally
  (TTL 6h). Endpoints: CNB (primary, China) → GitHub (fallback).
- Data flow: `internal/provider/*` discovers versions from trusted mirrors (weekly,
  via `.github/workflows/discover.yml`) → rolling PR `bot/catalog-discovery` →
  auto-merge (CI green, no conflicts) → **Publish catalog** workflow builds, signs,
  and publishes immutable releases to both CNB and GitHub.
- Humans can also edit `data/catalog-input.json` directly and open data PRs.

## 2. Architecture map

| Path | Role |
|---|---|
| `data/catalog-input.json` | The catalog data (snapshot-shaped, validated input; currently sequence 23) |
| `cmd/catalogctl/` | CLI: `validate`, `build`, `latest`, `sign`, `verify`, `discover`, `assemble`, `public-key` |
| `internal/snapshot/` | Snapshot/Latest types, validation, canonical JSON, `BuildLatest` |
| `internal/signing/` | Detached Ed25519 envelope sign/verify |
| `internal/provider/` | Version discovery from mirrors: Temurin (TUNA), Dragonwell (releases.json), BiSheng (huaweicloud), Maven/Groovy/Tomcat (aliyun trees), Gradle/Ant/JMeter (Tencent/aliyun), Spring Boot CLI (aliyun maven-metadata) |
| `schema/*.json` | JSON Schema for catalog-v1 / latest-v1 / signature-envelope-v1 |
| `.github/workflows/` | `ci.yml` (validate+test+vet), `discover.yml` (weekly), `publish.yml` (build/sign/publish) |
| `fixtures/minimal-v1.json` + `.sha256` | Minimal publish smoke-test fixture |

Client contract (must not drift — see §5): `jkv` repo `internal/catalog/v1.go`
is the **authoritative client-side validator**; the client renders releases in
snapshot order and **`install <candidate>` (latest) returns `releases[0]`**, so
catalog ordering is client UX.

## 3. State when I took over (2026-12-09 audit)

> NOTE: A parallel agent session worked in this same directory and folded its
> work together with mine into local commit bf89a72 ("two work streams"), then
> my follow-ups landed as 5bc7f2f. The tree below describes the reconciled
> result; treat every item as landed in those two commits.

### Working
- `go test ./...`, `go vet` green; CI green.
- Signing/verify round-trip; snapshot determinism; latest-pointer binding.
- Published artifacts: GitHub + CNB releases `catalog-v1-000001…000019`,
  `catalog-latest` pointer (currently pointing at sequence 19, 2026-11-15).
- Manual `workflow_dispatch` of `publish.yml` works (verified dry-run on 2026-12-08).

### Broken / missing (audit findings, priority order)

**P0 — Publication chain silently broken since 2026-11-15.**
- Every scheduled `discover.yml` run since Nov 15 "fails" at the final step:
  `gh workflow run publish.yml` → **HTTP 403**, because `CATALOG_DISCOVERY_TOKEN`
  (a fine-grained PAT) lacks **Actions: write**. PRs merge, publication never runs.
- Consequence: main is at sequence 23 (2026-12-07) but users receive sequence 19.
  Three weeks of discovered versions are unpublished.
- Fix: remove the fragile wait-loop+dispatch from `discover.yml`; trigger
  `publish.yml` from `push` to `main` with `paths: ['data/**']` (works with
  `GITHUB_TOKEN`, no PAT escalation needed). Keep manual dispatch.
- Add a monotonic sequence guard in publish (refuse sequence ≤ published).

**P1 — Catalog ordering is wrong → client installs wrong "latest".**
- `assemble` sorts releases by **reverse string** (`sortedMapKeys`). The client's
  `install java` takes `releases[0]`, so today `jkv install java` = Temurin **8**
  (not 25), `install tomcat` = 9.0.124 (not 11.0.29), `install ant` = 1.9.16
  (not 1.10.18). Breaks harder when 2-digit majors appear (Gradle 10, etc.).
- Fix: numeric version comparison everywhere (`internal/versions`), and **enforce
  descending order per vendor in `snapshot.Validate`** so the catalog contract is
  machine-checked.

**P1 — 9 dead artifact URLs in live catalog.**
- spring-boot-cli 1.0.2.RELEASE…2.2.13.RELEASE 404 on maven.aliyun.com (276 unique
  URLs probed 2026-12-08). Client `install springboot 2.x` fails.
- Fix: new `catalogctl check` (bounded-concurrency liveness probe); prune dead
  URLs during discovery assembly; annotate removals in the discovery PR body.

**P1 — Zero checksums on all 1,322 artifacts.**
- Client verifies SHA-256 at download and shows `integrity_level` ("checksum" vs
  "https-only"). Without checksums the catalog cannot detect a tampered/mismatched
  mirror file — the product's core security promise is off by default.
- Availability verified (2026-12-08): BiSheng publishes `.sha256` beside every
  archive ✓; Gradle publishes `.sha256` at services.gradle.org ✓ (Tencent mirror
  strips them); Temurin checksums via Adoptium API ✓ (TUNA strips `.sha256.txt`);
  Dragonwell/Apache tools: no sha256 anywhere (Apache ships sha512 only — client
  supports sha256 only, do **not** widen the algorithm enum yet).
- Fix: per-provider checksum discovery where upstream sha256 exists; honest
  `source` (`upstream`/`mirror`) + `source_url`; optional `catalog-computed`
  compute pass for new artifacts with size caps.

**P1 — Producer/client validation drift (safety net holes).**
- Client `v1.go` rejects private/localhost URLs, non-v1 platforms, reserved
  `home_env`, oversized identifiers/URLs, bad checksum shapes, bad redirect hosts,
  count limits, control characters. Producer `snapshot.Validate` accepts many of
  these → we could publish a snapshot **every client rejects** (fleet-wide outage).
- Fix: port the full client rule set into `snapshot.Validate` with table-driven
  tests mirroring client `testdata/` cases. Producer must be ≥ client strictness.

**P2 — Discovery fragility / DX.**
- Serial HTTP discovery (~60–75s), no retries (one transient 5xx kills the week's
  run), PR body is static text (no human-readable change summary).
- Fix: retries with backoff, bounded concurrency, `catalogctl diff` summary into
  the PR body, `gofmt` + fixture-hash checks in CI.

## 4. Competition and positioning

Category peers: **SDKMAN!** (de-facto JVM tool manager; broad candidates, checksums
for most, bash-based, no signed catalog), **mise** (fast, huge registry, checksums
optional per tool), **asdf** (plugin-based, slow, no signing), **jabba/jenv**
(JDK-only). jkv's differentiators to protect and sharpen:

1. **Signed, immutable, revocable catalog with anti-rollback** — nobody in this
   category has the full chain today. Checksums must be default-on to complete it.
2. **China-first mirrors + CNB/GitHub dual endpoints** — SDKMAN/mise are painful on
   CN networks; this is the moat, so mirror liveness checks matter more here.
3. **Correctness of "latest"** — a version manager that installs Java 8 when the
   user asks for latest loses to SDKMAN instantly; ordering is therefore P1.

Bar to clear: SDKMAN's breadth + mise's polish + our signing. Every artifact we
ship should have a checksum when upstream publishes one; every URL should be
verified live at least weekly; every published snapshot must be client-parseable.

## 5. Hard constraints (do not break)

- **Immutability**: published snapshots are never rewritten; fixes go forward via
  `sequence++`; revocations for security. `latest.json` re-points only.
- **Client compatibility**: `min_client_version: 0.0.1`; client tolerates unknown
  JSON fields but validates strictly. Producer must stay ≥ client strictness
  (`fishandsheep/jkv` `internal/catalog/v1.go`). Don't add algorithm/field shapes
  the released client can't parse (e.g., no sha512 until client supports it).
- **Snapshot size**: client caps at **8 MiB** (`maxSnapshotBytes`). Current data
  ≈ 600 KB — keep it lean; count limits: 500 candidates / 50k releases / 100k artifacts.
- **Sequences** must fit `catalog-v1-NNNNNN` (≤ 999999).
- **Data honesty**: checksum `source` must reflect reality; never claim a
  self-computed hash as `upstream`.
- **Fail-closed discovery**: a failed mirror probe must abort the run (no PR) rather
  than publish a catalog with silently missing vendors.

## 6. Work plan (execution state)

- [x] Audit + handoff (this file)
- [x] P0: publish-on-push pipeline (`publish.yml` push trigger, `discover.yml`
      simplification, sequence monotonic guard) — landed bf89a72/5bc7f2f
- [x] P1: numeric ordering (`internal/versions`, provider sorts, validate
      enforcement, ParseLenient for historical data) — landed
- [x] P1: validation parity with client `v1.go` + full test matrix — landed
- [x] P1: checksum harvesting (BiSheng `.sha256`, Gradle official `.sha256`,
      Temurin via Adoptium API; honest sources) — landed
- [x] P1: `catalogctl check` liveness + pruning; `merge` union (retains
      downloadable history); `checksums` backfill (catalog-computed, capped);
      `diff` summaries — landed
- [x] Data refresh (sequence 24): **checksum coverage 1286/1298 unique URLs
      (99%)**, 9 dead springboot releases pruned, ordering fixed — landed
- [x] Docs refresh (README, authoring) — landed
- [x] **Client-parity proof**: ran our built snapshot through the real jkv
      client validator (`ParseSnapshot`/`ParseLatest`): ACCEPTED; `install
      java` → 25.0.5.1+2-temurin, tomcat → 11.0.29, ant → 1.10.18, maven →
      3.10.2, gradle → 9.9.3, springboot → 4.2.0, all `integrity=checksum`
- [x] Publish sequence 24 and verify GitHub + CNB bytes — done 2026-12-09
- [ ] Follow-ups (needs human/product decision):
  - Grant `CATALOG_DISCOVERY_TOKEN` Actions:write **not required anymore** (push
    trigger replaced dispatch) — no action needed.
  - Consider adding candidates (Kotlin? SBT? JDK vendors: Microsoft OpenJDK,
    Corretto via API) — product decision, keep small and reviewed.
  - sha512 flip (DONE 2026-12-09, sequence 26): jkv v0.0.5 shipped end-to-end
    sha256|sha512 support; `min_client_version` raised to 0.0.5 and
    `assemble --apache-sha512` enabled in discover.yml. Maven/ant/jmeter/
    tomcat now carry upstream sha512; groovy/spring-boot-cli upstream sha256;
    coverage 1304/1304 (100%). No users existed pre-flip, so no migration.
    Also fixed `runAssemble` flag parsing (the `len(args)!=5` check rejected
    `--apache-sha512` — would have failed Monday's cron).
  - Snapshot compression/subsetting if catalog grows past ~2 MiB.

## 7. Verification checklist for any change here

```sh
gofmt -l cmd internal
go test -race ./...
go vet ./...
go run ./cmd/catalogctl validate data/catalog-input.json
go run ./cmd/catalogctl build data/catalog-input.json /tmp/catalog-v1.json
go run ./cmd/catalogctl check /tmp/catalog-v1.json --concurrency 16   # liveness
go run ./cmd/catalogctl latest /tmp/catalog-v1.json catalog-v1.json /tmp/latest.json
```

Publish = push to `main` touching `data/**` (auto), or manual dispatch with
`dry_run=false`. Dry-run dispatch:

```sh
gh api repos/fishandsheep/jkv-catalog/actions/workflows/publish.yml/dispatches \
  -X POST --input - <<< '{"ref":"main","inputs":{"data_file":"data/catalog-input.json","dry_run":true}}'
```

## 8. Environment notes

- Local clone was stale at sequence 19; now synced to `c4420cb` (sequence 24
  published).
- `gh` is authenticated as `fishandsheep` (write access; used for PR #44 and
  merges).
- `main` is gated by ruleset `protect-main`: all changes must go through a PR
  with CI check `test` green (no direct pushes, no bypass, squash allowed).
  PR attribution matters (`require_extra_approval_for_unattributed_changes`),
  so keep commit author = pusher.
- Repo secret `CATALOG_DISCOVERY_TOKEN` (a PAT) exists — the discovery PR and
  auto-merge chain uses it; its lack of `actions:write` no longer matters
  because publication is push-triggered.
- Signing key, `CATALOG_KEY_ID`, and CNB endpoint vars/secrets live in the
  `catalog-publication` Environment only. The jkv client's public key is
  injected at its release build time, so signature verification of published
  bytes can only be done from a released client build; CI verifies bytes and
  bindings on both endpoints.
- CNB endpoint verification ran inside the publish workflow (asset hash +
  size + byte compare) and passed for `catalog-v1-000024`.
- `.thinkrail/` is tool-local context, gitignored — ignore it.
