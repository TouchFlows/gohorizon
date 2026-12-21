# GoHorizon — CRA readiness file (future commercial edition)

**Status:** pre-launch preparation. This is not legal advice. Legal review is open.
**Date started:** 21 December 2026.
**Owner:** to assign (open decision).

## What this covers

This folder prepares the evidence for the future **GoHorizon commercial enterprise
edition** under the EU Cyber Resilience Act (Regulation (EU) 2024/2847, the CRA).

- **In preparation:** the future commercial EULA edition of GoHorizon. Customers will
  self-host it. It is **not sold or on the market yet**. No manufacturer duty is active
  today.
- **Open-source edition:** this repository, the GoHorizon Community Edition, is licensed
  under Apache-2.0. It is live now to gain traction. The commercial enterprise features
  will be sold separately under a commercial EULA in a private repository. This folder
  does not change any licence or commercial term.

Read the TouchFlows CRA conformity plan (21 December 2026) as the higher-level source.
No product from TouchFlows is an in-scope CRA product on the market today.

## Documents in this folder

| Document | Purpose |
|---|---|
| [scope-and-classification.md](scope-and-classification.md) | Product scope, delivery model, category, conformity route, open decisions |
| [product-register.md](product-register.md) | CRA product register with delivery model, role, category and support record |
| [risk-assessment.md](risk-assessment.md) | Cybersecurity risk assessment for the planned commercial edition |
| [enterprise-service-threat-model.md](enterprise-service-threat-model.md) | Threat model for the planned commercial enterprise service (assets, trust boundaries, threats, residual risk, assumptions) |
| [technical-documentation.md](technical-documentation.md) | Annex VII technical file index and evidence map |
| [support-period-and-versioning.md](support-period-and-versioning.md) | Support period, version identification, update path, advisories |
| [vulnerability-handling.md](vulnerability-handling.md) | Vulnerability handling and coordinated disclosure policy |
| [incident-reporting-runbook.md](incident-reporting-runbook.md) | Reporting procedure with 24-hour and 72-hour deadlines and templates |
| [annex-ii-user-instructions.md](annex-ii-user-instructions.md) | Draft Annex II user security instructions |
| [eu-declaration-of-conformity-template.md](eu-declaration-of-conformity-template.md) | EU declaration of conformity template (not a completed declaration) |
| [self-assessment-module-a.md](self-assessment-module-a.md) | Module A self-assessment record template (not completed) |
| [supplier-due-diligence.md](supplier-due-diligence.md) | Third-party component and service due diligence record |
| [release-signing-key.md](release-signing-key.md) | Release signing public key, fingerprint, verification and open provisioning steps |
| [release-checklist.md](release-checklist.md) | Gate that must pass before a commercial release |

## How to run the release gate

The gate checks that the required CRA evidence files exist with their required markers.
It does not certify compliance.

```sh
go run ./cmd/cragate check
```

For a commercial release, use the release mode. It also fails when
`packages/laravel/composer.lock` is missing or has no production packages, so the
release cannot ship without PHP components:

```sh
go run ./cmd/cragate check -release
```

Generate a CycloneDX SBOM for a release candidate with the existing Go toolchain and
the lock files in this repository (no new tools or dependencies):

```sh
go run ./cmd/cragate sbom -release -version 0.1.0-m1 -out gohorizon-sbom.cdx.json
```

The gate is in CI as a documentation check. Passing it only proves that the evidence
set is present in the repository.

## Release evidence workflow

`.github/workflows/release.yml` runs on `v*` release tags. It does not create a
GitHub release, publish packages or deploy. In a clean checkout on the tag it:

1. Resolves the PHP lock file so the release gate and SBOM cover PHP components.
2. Runs `go run ./cmd/cragate check -release`.
3. Builds `dist/gohorizon` and writes the SBOM with
   `go run ./cmd/cragate sbom -release -version <tag> -out dist/gohorizon-sbom.cdx.json`.
4. Writes the manifest with `go run ./cmd/cragate evidence -tag <tag> -commit <sha> -binary <binary> -sbom <sbom> -out <manifest>`.
5. Collects CRA evidence, generates `dist/SHA256SUMS` with `cragate checksums`,
   signs it with the `CRA_SIGNING_PRIVATE_KEY` GitHub secret using `cragate sign`,
   and verifies it with the repository public key using `cragate verify`.
6. Uploads the binary, SBOM, manifest, checksums, signature and CRA evidence files as workflow artifacts.

`.github/workflows/vulnerability-audit.yml` runs the component vulnerability audit
daily and on manual dispatch, without a release secret, so components are checked
between releases as well as on each push and pull request.

A good artifact set contains:

- `gohorizon`: the release binary built from the tagged commit.
- `gohorizon-sbom.cdx.json`: the CycloneDX SBOM with Go, npm and PHP components.
- `gohorizon-release-manifest.json`: tag, commit, Go version, timestamp, and the
  SHA-256 of the binary, SBOM and every required CRA evidence file.
- `SHA256SUMS`: SHA-256 hashes of every uploaded artifact file.
- `SHA256SUMS.sig`: detached Ed25519 signature over `SHA256SUMS`.
- `cra-evidence/`: `SECURITY.md` and the `docs/cra/` files whose hashes are in the
  manifest.

The expected public key and its fingerprint are in the repository:
`docs/cra/release-signing-public-key.pem` and
`docs/cra/release-signing-public-key.fingerprint`. See
[release-signing-key.md](release-signing-key.md). The public key is currently a
placeholder and the key provisioning steps are open.

Run the same steps locally before a release tag:

```sh
(cd packages/laravel && composer update --no-install --no-scripts --no-plugins --no-interaction --no-progress)
go run ./cmd/cragate check -release
mkdir -p dist
go build -trimpath -o dist/gohorizon ./cmd/gohorizon
go run ./cmd/cragate sbom -release -version v0.1.0 -out dist/gohorizon-sbom.cdx.json
go run ./cmd/cragate evidence -tag v0.1.0 -commit "$(git rev-parse HEAD)" \
  -binary dist/gohorizon -sbom dist/gohorizon-sbom.cdx.json \
  -out dist/gohorizon-release-manifest.json
mkdir -p dist/cra-evidence/docs
cp SECURITY.md dist/cra-evidence/SECURITY.md
cp -R docs/cra dist/cra-evidence/docs/cra
go run ./cmd/cragate checksums -dir dist -out dist/SHA256SUMS
go run ./cmd/cragate sign -key-env CRA_SIGNING_PRIVATE_KEY \
  -checksums dist/SHA256SUMS -out dist/SHA256SUMS.sig
go run ./cmd/cragate verify \
  -checksums dist/SHA256SUMS -signature dist/SHA256SUMS.sig \
  -public-key docs/cra/release-signing-public-key.pem \
  -fingerprint "$(tr -d '[:space:]' < docs/cra/release-signing-public-key.fingerprint)"
```

## Marking convention

- **OPEN (legal):** needs counsel review.
- **OPEN (business):** needs a product-owner or launch decision.
- **OPEN (engineering):** needs implementation or verification work.

None of the documents here claim legal compliance, CE marking, or a completed
declaration of conformity.
