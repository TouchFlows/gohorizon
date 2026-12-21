# Technical documentation index (Annex VII preparation)

**Status:** draft structure for pre-launch preparation. Not legal advice. Legal review is open.

This file is the index of the technical file for the future GoHorizon commercial
enterprise edition. Keep the technical documentation and evidence for at least 10 years
after placing the product on the market, or longer if the support period is longer.

**OPEN (legal):** confirm the Annex VII items against the final product and the chosen
Module A self-assessment.

## 1. Product description

| Item | Location | State |
|---|---|---|
| Product name and versions | `internal/version/version.go`; release notes | Existing, version policy draft in `support-period-and-versioning.md` |
| Intended purpose | `README.md`; `risk-assessment.md` | Draft for commercial edition open |
| Product scope and classification | `scope-and-classification.md` | Draft |
| Open-source / commercial split | `scope-and-classification.md`; `docs/architecture/open-core-design.md` | Design recorded; final commercial scope open |
| Hardware and software prerequisites | `README.md`; `annex-ii-user-instructions.md` | Draft |

## 2. Design and development

| Item | Location | State |
|---|---|---|
| Architecture | `README.md`; `docs/architecture/`; ADRs in `docs/adr/` | Existing |
| Security architecture and controls | `risk-assessment.md`; ADRs 0009, 0010, 0011, 0018, 0020 | Existing |
| Build and release flow | `.github/workflows/ci.yml`; `release-checklist.md` | Existing CI; release signing open |
| Dependency and licence inventory | `THIRD_PARTY_NOTICES`; `licenses/` | Existing, regenerated on dependency change |
| SBOM | `go run ./cmd/cragate sbom` | New; generate for each release |
| Vulnerability handling process | `vulnerability-handling.md` | Draft |
| Risk assessment | `risk-assessment.md` | Draft |

## 3. Verification and test evidence

| Item | Command or location | State |
|---|---|---|
| Go unit and race tests | `go test -race -count=1 ./...` | Existing CI |
| Format and vet | `gofmt -l .`; `go vet ./...` | Existing CI |
| Dashboard tests and bundle check | `cd web && npm test`; bundle check in CI | Existing CI |
| Alerting rules | `promtool check rules` and `promtool test rules` | Existing CI |
| Acceptance and browser suites | `GOHORIZON_E2E=1` suites | Existing CI |
| CRA evidence gate | `go run ./cmd/cragate check` | New; in CI |
| Commercial service tests | Private repository | **OPEN (engineering):** attach test evidence |

## 4. Release records and evidence archive

For each commercial release, record and archive:

- Version identifier and release date.
- SBOM file (`*.cdx.json`) and its hash.
- Risk assessment review record.
- Test run results (CI run link or exported logs).
- Security notes and any open advisories.
- Signed release checklist (`release-checklist.md`).
- Date of first placing on the market and the support end date.

**OPEN (business):** name the archive location, owner and access rules for the 10-year
evidence retention.

## 5. Compliance and assessment records

| Item | Location | State |
|---|---|---|
| EU declaration of conformity | `eu-declaration-of-conformity-template.md` | **Template only — not completed** |
| Module A self-assessment record | To create for first commercial release | **OPEN (legal/business)** |
| CE marking plan | To decide for the installed product | **OPEN (business/legal)** |
| User instructions (Annex II) | `annex-ii-user-instructions.md` | Draft |

No document in this folder is a claim of conformity. CE marking is not authorised by
this repository work.
