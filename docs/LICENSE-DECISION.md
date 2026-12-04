# GoHorizon — License Decision

## Current decision (2026-12-04)

The Community Edition is licensed under the **Apache License 2.0**. The product owner authorised
this, and `LICENSE` was replaced with the Apache-2.0 text. `NOTICE`, `README.md`, `CONTRIBUTING.md`
and `packages/laravel/composer.json` were updated in the same change.

Open items before the change can be called complete (see `architecture/licence-provenance-audit.md`
§8): the signature of the copyright assignment to the company (C1, drafted in
`architecture/c1-cession-droits-auteur.fr.md`), the trademark policy (C2), and gates G3, G4, G6, G7.

Commercial modules stay under a proprietary commercial EULA in a separate repository (design §6.1).

## Previous decision (November 2026), superseded

GoHorizon is licensed under the **PolyForm Noncommercial License 1.0.0**, recorded in the
repository root as [`LICENSE`](../LICENSE) and chosen in November 2026.

- Noncommercial use, including changes and redistribution, is free.
- Commercial use requires a license from the maintainer.
- Attribution travels with the software through the `Required Notice:` line the license
  propagates, which ships in [`NOTICE`](../NOTICE) and in the README's license section.

## Why this license

1. **It matches the intended grant.** The project is meant to be readable, auditable and
   adaptable by individuals, students, evaluators and other noncommercial users, while commercial
   operation is reserved to the maintainer. PolyForm Noncommercial is written for exactly that
   split, so the grant does not have to be drafted and defended by hand.
2. **It carries attribution without editing the text.** The license's *Notices* clause requires
   anyone who redistributes to pass on the terms plus any plain-text lines beginning with
   `Required Notice:`. That satisfies the attribution requirement while leaving the license text
   verbatim, which keeps it matching its SPDX identifier.
3. **It is standardized.** PolyForm Noncommercial 1.0.0 is published by the PolyForm Project and
   listed by SPDX as `PolyForm-Noncommercial-1.0.0`, so the package manifest can name it and
   readers can recognise it instead of reading bespoke terms.
4. **It leaves the copyright holder's options open.** The maintainer keeps copyright, so a later
   move to a permissive or copyleft license remains possible; nothing in this choice is
   irreversible.

## What this choice costs

- **It is not open source.** SPDX marks PolyForm Noncommercial as not OSI-approved. The README,
  the repository description and the sponsorship copy therefore say *source-available*, and no
  document may call GoHorizon open source.
- **GitHub will not name the license.** GitHub's license detector does not recognise PolyForm
  licenses, so the repository sidebar reads "Other" / `NOASSERTION`. The `LICENSE` file is the
  authoritative grant; the sidebar label is cosmetic.
- **Adoption is narrower.** A company cannot run GoHorizon in production without a license, which
  will cost stars, issue reports and contributions from exactly the organizations most likely to
  sponsor. This was accepted deliberately in exchange for a commercial licensing channel;
  PolyForm Perimeter 1.0.0 (free use except in competing products) is the retreat position if
  that trade proves wrong.
- **Commercial licensing must be answered.** The README points commercial users at the maintainer,
  so requests need a reply and, ideally, stated terms.

## Options that were considered

| License | Why it was not chosen |
|---|---|
| MIT | Permits commercial use; no licensing channel, no attribution requirement. |
| Apache License 2.0 | Same, with a patent grant; still no commercial reservation. |
| GNU GPL v3 | Copyleft, but commercial use is allowed, so it reserves nothing. |
| GNU AGPL v3 | Covers hosted modifications, still permits commercial service operation. |
| PolyForm Perimeter 1.0.0 | Allows internal commercial use; kept as the fallback if adoption matters more than licensing revenue. |
| Business Source License 1.1 | Delays open sourcing to a change date and converts automatically; rejected because the reservation would expire without a new decision. |
| CC BY-NC 4.0 | Creative Commons recommends against using its licenses for software: no source-distribution terms, no patent grant, incompatible with major software licenses. |

The earlier draft of this document listed only MIT, Apache-2.0, GPL-3.0 and AGPL-3.0, all of which
permit commercial use. The decision above is outside that set by design.

## Conditions to keep

- Keep `LICENSE` verbatim. To change the grant, adopt a new versioned license text rather than
  editing this one.
- Keep the `Required Notice:` line identical in `NOTICE` and the README; both are what the
  license's *Notices* clause propagates.
- Contributions are accepted under the same license. `CONTRIBUTING.md` tells contributors to read
  the license before submitting code; no separate contributor agreement exists.
- Name the license in package manifests as `PolyForm-Noncommercial-1.0.0`;
  `packages/laravel/composer.json` already does.
- Revisit the Perimeter fallback if the noncommercial restriction is measurably suppressing
  adoption or sponsorship.

This record is not legal advice. It documents the maintainer's decision and the reasoning behind
it; consult qualified counsel if the consequences become material.
