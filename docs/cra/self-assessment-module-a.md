# Module A self-assessment record — TEMPLATE ONLY

> **THIS IS NOT A COMPLETED SELF-ASSESSMENT.** It is an empty record for pre-launch
> preparation. It is not signed. A completed record needs the technical documentation
> and legal review. Do not treat it as proof of conformity.

## 1. Product and version

- Product: GoHorizon commercial enterprise edition, version [VERSION]
- Manufacturer: [COMPANY LEGAL NAME, ADDRESS]
- Date of assessment: [DATE]
- Assessor: [NAME, ROLE]

## 2. Route and basis

- Conformity assessment procedure: internal control, Module A.
- Category: default category. Recheck Annex III and Annex IV before release.
- Open-source and commercial split considered: [YES/NO, DETAILS]

## 3. Checks against the requirements

| Requirement | Evidence | Result | Notes |
|---|---|---|---|
| Cybersecurity risk assessment kept current | `docs/cra/risk-assessment.md` | [PASS / GAP / N/A] | |
| Secure defaults and access control | Risk assessment; configuration validation; authentication and roles | [PASS / GAP / N/A] | |
| Protection against unauthorised access | TLS guidance, roles, CSRF, machine tokens, network guidance | [PASS / GAP / N/A] | |
| Secure update path and version identification | `support-period-and-versioning.md` | [PASS / GAP / N/A] | |
| Vulnerability handling for the support period | `vulnerability-handling.md`; `SECURITY.md` | [PASS / GAP / N/A] | |
| Support period stated at purchase | `support-period-and-versioning.md` | [PASS / GAP / N/A] | |
| Technical documentation under Annex VII | `technical-documentation.md` | [PASS / GAP / N/A] | |
| SBOM generated for the release | `go run ./cmd/cragate sbom` result | [PASS / GAP / N/A] | |
| Annex II user information | `annex-ii-user-instructions.md` | [PASS / GAP / N/A] | |
| EU declaration of conformity prepared | `eu-declaration-of-conformity-template.md` | [PASS / GAP / N/A] | |
| Incident reporting procedure ready | `incident-reporting-runbook.md` | [PASS / GAP / N/A] | |
| CE marking method decided | [DECISION REFERENCE] | [PASS / GAP / N/A] | |

## 4. Gaps and actions

| Gap | Action | Owner | Due date | Closed |
|---|---|---|---|---|
| [gap] | [action] | [owner] | [date] | [yes/no] |

## 5. Result and sign-off

- Overall result: [NOT ASSESSED / GAPS OPEN / READY FOR LEGAL REVIEW]
- Open legal items: [LIST OR REFERENCE]
- Technical file location: [ARCHIVE PATH]

| Role | Name | Date | Signature |
|---|---|---|---|
| Assessor | | | |
| Security owner | | | |
| Legal reviewer | | | |

## 6. Open points

- **OPEN (legal):** confirm the Module A route and this record format.
- **OPEN (engineering):** complete the checks against a real release candidate.
- **OPEN (business):** name the assessor, signatory and archive owner.
