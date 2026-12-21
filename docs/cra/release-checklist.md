# Commercial release checklist (CRA evidence gate)

**Status:** draft gate for pre-launch preparation. It is not a legal compliance
certificate.

Use this checklist before the first commercial sale of the GoHorizon enterprise
edition and before every commercial release. A release must not be published until
every required item is present and the open legal and business decisions recorded
below are closed or accepted in writing.

## Automated gate

```sh
go run ./cmd/cragate check -release
```

The gate fails when a required evidence file is missing, is empty, or misses its
required marker, and when `packages/laravel/composer.lock` is missing or has no
production packages. It does not prove compliance.

## Evidence required in the repository

- [ ] `docs/cra/README.md`
- [ ] `docs/cra/scope-and-classification.md`
- [ ] `docs/cra/product-register.md`
- [ ] `docs/cra/risk-assessment.md`
- [ ] `docs/cra/enterprise-service-threat-model.md`
- [ ] `docs/cra/technical-documentation.md`
- [ ] `docs/cra/support-period-and-versioning.md`
- [ ] `docs/cra/vulnerability-handling.md`
- [ ] `docs/cra/incident-reporting-runbook.md` (24-hour and 72-hour deadlines)
- [ ] `docs/cra/annex-ii-user-instructions.md` (Annex II)
- [ ] `docs/cra/eu-declaration-of-conformity-template.md` (template only, not signed)
- [ ] `docs/cra/self-assessment-module-a.md` (template only, not completed)
- [ ] `docs/cra/supplier-due-diligence.md`
- [ ] `docs/cra/release-checklist.md`
- [ ] `SECURITY.md`

## Release evidence to generate and archive

- [ ] Version identifier set in `internal/version/version.go` and in release notes.
- [ ] PHP dependencies installed so `packages/laravel/composer.lock` exists (it is gitignored).
- [ ] Component vulnerability audit run before the SBOM, so the PHP lock file is current and matches the audited set.
- [ ] SBOM generated: `go run ./cmd/cragate sbom -release -version <version> -out <file>`.
- [ ] SBOM includes Go, npm and PHP components.
- [ ] Release manifest written with `go run ./cmd/cragate evidence -tag <tag> -commit <sha> -binary dist/gohorizon -sbom dist/gohorizon-sbom.cdx.json -out dist/gohorizon-release-manifest.json`.
- [ ] Checksums generated: `go run ./cmd/cragate checksums -dir dist -out dist/SHA256SUMS`.
- [ ] Detached signature created with `go run ./cmd/cragate sign -key-env CRA_SIGNING_PRIVATE_KEY -checksums dist/SHA256SUMS -out dist/SHA256SUMS.sig`.
- [ ] Signature and every artifact hash verified with `go run ./cmd/cragate verify -checksums dist/SHA256SUMS -signature dist/SHA256SUMS.sig -public-key docs/cra/release-signing-public-key.pem -fingerprint <expected>`.
- [ ] Release evidence workflow on the `v*` tag uploads the binary, SBOM, manifest, checksums, signature and CRA evidence files.
- [ ] A good artifact set contains: `gohorizon`, `gohorizon-sbom.cdx.json`, `gohorizon-release-manifest.json`, `SHA256SUMS`, `SHA256SUMS.sig` and `cra-evidence/` (`SECURITY.md` plus `docs/cra/`). The manifest records the tag, commit, Go version, timestamp and SHA-256 of the binary, SBOM and every required evidence file.
- [ ] SBOM stored with the release and its hash recorded.
- [ ] `go test -race -count=1 ./...` passes.
- [ ] CI passes, including the CRA evidence gate.
- [ ] Risk assessment reviewed for this release.
- [ ] Component vulnerability audit passes in CI and in the scheduled vulnerability-audit workflow, or the same checks run locally and the result is archived:
      - Go: `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...`
      - npm dashboard: `cd web && npm audit --omit=dev --audit-level=high`
      - npm SDK: `cd sdk/node && npm audit --omit=dev --audit-level=high`
      - PHP: `cd packages/laravel && composer update --no-install --no-scripts --no-plugins --no-interaction --no-progress && composer audit --locked --no-dev --no-interaction`
- [ ] Record the audit result in the release evidence. A known vulnerability is fixed or recorded with a risk decision before release.
- [ ] Security notes or advisory prepared if the release fixes a vulnerability.
- [ ] Support period and end date recorded for this version.
- [ ] `THIRD_PARTY_NOTICES` and `licenses/` match the SBOM dependencies.

## Legal and business decisions (must close before first commercial sale)

- [ ] Assign a CRA owner. **OPEN (business)**
- [ ] Confirm launch scope, launch date and open-source/commercial split. **OPEN (business/legal)**
- [ ] Legal review of scope, classification and Module A route. **OPEN (legal)**
- [ ] Complete and sign the EU declaration of conformity. **OPEN (legal/business)**
- [ ] Decide CE marking method for the installed product. **OPEN (business/legal)**
- [ ] Approve Annex II user instructions. **OPEN (legal)**
- [ ] Register ENISA Single Reporting Platform access and record CSIRT France contact. **OPEN (business/engineering)**
- [ ] Run the incident-reporting tabletop exercise. **OPEN (business)**
- [ ] Provision the release signing key: replace `docs/cra/release-signing-public-key.pem`, record the fingerprint in `.fingerprint`, and store the private key as GitHub secret `CRA_SIGNING_PRIVATE_KEY`. **OPEN (engineering/business)**
- [ ] Decide the key rotation and revocation process. **OPEN (business)**
- [ ] Define the update channel. **OPEN (engineering/business)**
- [ ] Define the 10-year technical file archive and owner. **OPEN (business)**
- [ ] Publish the security contact address. **OPEN (business)**

## Sign-off (record in the release archive)

| Role | Name | Date | Decision |
|---|---|---|---|
| Release owner | | | |
| Security owner | | | |
| Legal reviewer | | | |

No release may state that GoHorizon is CRA compliant, CE marked or covered by a
completed declaration of conformity until the legal items above are closed.
