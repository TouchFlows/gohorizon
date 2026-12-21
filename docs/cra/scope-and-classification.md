# Product scope and classification

**Status:** pre-launch assessment. Not legal advice. Legal review is open.

## 1. Product in preparation

| Item | Current answer |
|---|---|
| Product | GoHorizon commercial enterprise edition |
| Delivery model (planned) | Customer self-hosting |
| Open-source part | GoHorizon Community Edition in this repository, Apache-2.0 |
| Commercial part (planned) | Enterprise management service under a separate commercial EULA, in a private repository; integrates through public contracts (`pkg/jobs`, HTTP API) |
| On the market today? | **No.** The commercial edition is not sold. |
| Manufacturer duty today? | **No.** Duties start when the commercial edition is placed on the EU market. |
| CRA category (planned) | Default category. Queue operations and worker orchestration are not expected to match Annex III or Annex IV lists. |
| Conformity route (planned) | Internal control, Module A (self-assessment). No notified body expected. |
| Applicable dates | Reporting duties from first placing on the market; full conformity required for products placed on the market from 11 December 2027, or earlier if the launch is after that date. |

**OPEN (business):** confirm the launch scope, launch date, and which exact parts are
the open-source part and which are the commercial EULA part.

**OPEN (legal):** confirm whether any delivered part is a separate product, whether the
open-source edition triggers open-source steward duties, and whether the Module A route
is correct for the final design.

## 2. Why the commercial edition is expected to be in scope

The CRA applies to software supplied for a customer to install or run. The planned
commercial edition is self-hosted by customers. When TouchFlows sells it, TouchFlows
becomes its manufacturer and places a product with digital elements on the EU market.
The open-source core and any required backend or dashboard would be covered as part of
that product where they support its functions.

The Community Edition remains an Apache-2.0 open-source project. It is not sold under
the commercial EULA, and this preparation does not alter its licence.

## 3. Out of scope (as recorded in the plan)

- Browser-only TouchFlows SaaS hosted on OVH servers (BuzzCasting, connect-next,
  Connect/BuzzConnect Discord, touchflows-lesechos) while hosted only by TouchFlows.
- `betteroffice-nextcloud` and its relay: pure FOSS, no clients or contracts.
- Internal tooling (`touchflows-deploy`), `touchflows.com`, Equi'Tey site/app while
  browser-only.
- Resold third-party platforms: TouchFlows is not the manufacturer.

**OPEN (business):** confirm that no client receives a customer-installed connector,
agent, binary, package or source outside this model.

## 4. Recheck before first sale

- [ ] Recheck Annex III and Annex IV against the final commercial feature set.
- [ ] Confirm the delivered artifact list and the split between Apache-2.0 and EULA parts.
- [ ] Confirm the launch date against the 11 December 2027 date.
- [ ] Record the final classification and route in the product register.
- [ ] Legal review of this classification.

## 5. References

- CRA Regulation (EU) 2024/2847: https://eur-lex.europa.eu/eli/reg/2024/2847/oj
- CRA summary: https://digital-strategy.ec.europa.eu/en/policies/cra-summary
- CRA open source: https://digital-strategy.ec.europa.eu/en/policies/cra-open-source
- CRA conformity assessment: https://digital-strategy.ec.europa.eu/en/policies/cra-conformity-assessment
