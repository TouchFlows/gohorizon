# C2 — Trademark policy for GoHorizon (draft)

> **DRAFT — NOT ADOPTED — NOT REVIEWED BY COUNSEL.**
> This draft prepares gate C2 in `licence-provenance-audit.md`. It is for the product owner to
> decide and for a French trademark attorney to review. Items marked **TO DECIDE** or **TO
> VERIFY** are not settled. Nothing here has been filed at INPI or EUIPO.

## 1. Why a policy is needed

GoHorizon's code is licensed under the Apache License, Version 2.0. Apache-2.0 (section 6) grants
no rights to use the names or logos of the licensor. Without a trademark policy, anyone may ship a
fork under the name "GoHorizon", and the name would then lose its value as a signal of origin.

The policy governs how people may use the name "GoHorizon" and its logo. It does not restrict the
code. Anyone may fork, modify and sell the software under Apache-2.0.

## 2. Owner

- **Owner of the marks:** [COMPANY LEGAL NAME], the company that receives the copyright assignment
  (C1). **TO DECIDE:** the owner must be the same entity as the copyright holder, so that the code
  and the name are not split.
- **Contact for permissions and reports:** [CONTACT ADDRESS]. **TO DECIDE.**

## 3. What is permitted without asking

You may use the name "GoHorizon" without permission to:

- Describe that your software is based on, derived from, or compatible with GoHorizon, for example
  "built on GoHorizon" or "compatible with GoHorizon 1.x".
- Refer to GoHorizon in documentation, tutorials, talks, articles, reviews and comparisons, provided
  the reference is accurate and does not suggest endorsement.
- Link to the official repository and documentation.
- Use the name in a factual statement about your own deployment, for example "our team runs
  GoHorizon in production".

## 4. What requires written permission

You may not, without written permission from the owner:

- Use "GoHorizon" as the name of a product, service, distribution, package or company that you
  offer, for example "GoHorizon Cloud", "GoHorizon Pro", "GoHorizon for Windows" as a product name.
- Use the logo, or a confusingly similar logo, in any product, website or marketing material.
- Use a name that combines "GoHorizon" with another word in a way that implies affiliation, for
  example "GoHorizon Hosting".
- Register a domain name, social-media handle, app-store listing or package name that contains
  "gohorizon" in a way that could be taken for an official one. **TO DECIDE:** reserve the official
  names.
- State or imply that the owner endorses, sponsors or certifies your product.

## 5. Modified versions

If you distribute a modified version of the software:

- You must not present the modified version as the official GoHorizon release, and you must not use
  the GoHorizon name or logo as its name.
- You must give the modified version a different name. You may say that it is "based on GoHorizon".
- You must keep the copyright and licence notices in `NOTICE` and `THIRD_PARTY_NOTICES`, as the
  licence requires.
- Unmodified redistribution (for example mirrors, container images built from the released source)
  may use the name, provided the artefact is identical to the official release and is not presented
  as a different product.

## 6. Forks, hosting and services

- A third party may run GoHorizon as a hosted service under Apache-2.0. It may describe the service
  as "GoHorizon-based" but may not use the GoHorizon name as the service name (section 4).
- **TO DECIDE:** whether the owner wants a specific hosting rule, for example a condition that hosted
  services must not describe themselves as official. Note that such a rule must not restrict the
  licence to the code.

## 7. Names of integrations

The name "Laravel" is a trademark of its owner. The policy takes no position on Laravel's marks.
GoHorizon may describe its compatibility with Laravel in factual terms ("for Laravel applications",
"compatible with Laravel 13"). It may not imply that Laravel endorses it, and it may not use the
Laravel logo.

**TO VERIFY:** the name "Horizon" is used for a Laravel package, Laravel Horizon. Before the name is
filed, run a clearance search (section 9) and decide whether the Laravel-related wording above is
enough.

## 8. Logo and visual identity

- The logo is protected by the copyright assignment (C1) and by trademark registration, if filed.
- Do not alter the logo, change its colours, or combine it with another logo.
- The owner may publish a short brand-usage page with downloads, if one is created. **TO DECIDE.**

## 9. Before the policy takes effect (gates)

1. **Clearance search.** Search "GOHORIZON" and "HORIZON" in classes 9 (downloadable software) and
   42 (software as a service) on the INPI register (data.inpi.fr), the EUIPO eSearch database and
   the WIPO Global Brand Database. Record the results. **TO VERIFY**, by a trademark attorney.
2. **Filing.** A French word mark at INPI in classes 9 and 42, in the owner's name. Consider an EU
   trademark at EUIPO. A French filing gives priority for six months for later filings. **TO
   DECIDE:** whether to file the logo as a figurative mark, and in which classes.
3. **Adoption.** The product owner adopts the policy and publishes it at the repository root or in
   `docs/`. **TO DECIDE:** the location.
4. **Consistency.** `README.md`, `NOTICE` and `CONTRIBUTING.md` link to the policy once adopted.

## 10. Enforcement

The owner may ask a user to change a name, a logo or a domain, and may take further action under
French trademark law (Code de la propriété intellectuelle) where the use is likely to confuse. Any
licence to use the marks granted to a third party must be in writing. **TO VERIFY** by counsel.

## 11. Points for counsel

- Whether the permitted-use list in section 3 is adequate for French and EU trademark law.
- Whether a trademark licence under Apache-2.0 needs a separate written grant. The draft assumes
  that it does, and that Apache-2.0 grants none.
- The effect of the permitted-use rules on contributors, whose contributions are under Apache-2.0.
- Whether to publish the policy in English only, or also in French.
