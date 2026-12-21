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
| [technical-documentation.md](technical-documentation.md) | Annex VII technical file index and evidence map |
| [support-period-and-versioning.md](support-period-and-versioning.md) | Support period, version identification, update path, advisories |
| [vulnerability-handling.md](vulnerability-handling.md) | Vulnerability handling and coordinated disclosure policy |
| [incident-reporting-runbook.md](incident-reporting-runbook.md) | Reporting procedure with 24-hour and 72-hour deadlines and templates |
| [annex-ii-user-instructions.md](annex-ii-user-instructions.md) | Draft Annex II user security instructions |
| [eu-declaration-of-conformity-template.md](eu-declaration-of-conformity-template.md) | EU declaration of conformity template (not a completed declaration) |
| [self-assessment-module-a.md](self-assessment-module-a.md) | Module A self-assessment record template (not completed) |
| [supplier-due-diligence.md](supplier-due-diligence.md) | Third-party component and service due diligence record |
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

## Marking convention

- **OPEN (legal):** needs counsel review.
- **OPEN (business):** needs a product-owner or launch decision.
- **OPEN (engineering):** needs implementation or verification work.

None of the documents here claim legal compliance, CE marking, or a completed
declaration of conformity.
