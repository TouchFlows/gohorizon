# G4 — Draft notice for MPL-2.0 component (for legal review)

> **DRAFT — NOT FOR DISTRIBUTION — NOT REVIEWED BY COUNSEL.**
> This draft prepares the third-party notice required when GoHorizon's Community binary, which
> is licensed under Apache-2.0, distributes `github.com/go-sql-driver/mysql`, licensed under
> MPL-2.0. It is not legal advice. Items marked **À VÉRIFIER** / **TO CONFIRM** need a decision.
> Gate G4 in `licence-provenance-audit.md` closes when this text is reviewed and placed in the
> distributed notices.

## 1. What the obligation is

`go-sql-driver/mysql` v1.11.0 is compiled into `cmd/gohorizon` through
`internal/jobs/provider/mysql.go`. GoHorizon does not modify its files. The consequences under
MPL-2.0 §3 are:

- **§3.1, source form.** Files of the driver distributed in source form stay under MPL-2.0. The
  Community repository does not distribute the driver's source, so this applies to any tarball or
  source bundle that includes `vendor/` or the module cache. Keep the licence text with it.
- **§3.2, executable form.** A distributed binary must make the source of the covered files
  available, and must say how to get it. The license may not be altered on those files. The binary
  may be under a different licence (Apache-2.0) as a "Larger Work" (§3.3), provided the driver's
  files remain MPL and their source is available.
- **§3.4, notices.** The copyright and licence notices in the driver must not be removed.
- **§5, no change of terms for the MPL files.** The MPL terms apply to the driver's files only, not to
  GoHorizon's own files.
- **No Exhibit A header is required** on files we did not modify. Exhibit A applies to new files we
  create under MPL, which we do not do for the driver.

## 2. Facts for the notice (verified 2026-12-04)

| Field | Value | Source |
|---|---|---|
| Component | `github.com/go-sql-driver/mysql` | `go.mod` line 7 |
| Version | v1.11.0 | `go.mod`; `go mod verify` reports "all modules verified" |
| Licence | Mozilla Public License Version 2.0 | `LICENSE` in the module (373 lines, title "Mozilla Public License Version 2.0") |
| Source location | `https://github.com/go-sql-driver/mysql/tree/v1.11.0` | Upstream tag. Confirm the tag exists before publishing. **TO CONFIRM** |
| Module hash | `h1:0dFnuu2mR7g+8Smo/rL18y1WnTLgVrHttzSahf20Gb4=` | `go.sum` line 13 |
| Modified by GoHorizon | No | Module is fetched unmodified; GoHorizon imports only |
| Where it is used | `internal/jobs/provider/mysql.go` (MySQL sink) | repository |

`go mod verify` confirms the module cache matches `go.sum`. It does not prove that upstream
v1.11.0 is unmodified. That needs a diff against the upstream tag. **TO CONFIRM.**

## 3. Draft notice text (for `THIRD_PARTY_NOTICES`, or the notices section of the binary's
documentation)

```text
This product includes software licensed under the Mozilla Public License, version 2.0.

Component:  github.com/go-sql-driver/mysql
Version:    v1.11.0
Copyright:  see the AUTHORS file in the component's source
Licence:    Mozilla Public License Version 2.0
Source:     https://github.com/go-sql-driver/mysql/tree/v1.11.0
            (the component is distributed unmodified by GoHorizon)

The complete text of the Mozilla Public License, version 2.0, is in the file
MPL-2.0.txt distributed with this product, and at https://mozilla.org/MPL/2.0/.
The source code of this component is available at the address above.
```

## 4. Actions to close G4 (not done)

1. Counsel reviews §1 and §3 of this draft, especially the wording of the source offer (§3.2) and
   whether an offer in the documentation is enough for the distribution channels used.
2. **Done 2026-12-04:** the component's `LICENSE` is copied verbatim to `licenses/MPL-2.0.txt`
   (373 lines, byte-identical to module `v1.11.0`), and to `licenses/go/github.com/go-sql-driver/mysql/`.
3. **Done 2026-12-04:** the notice text from §3 is in `THIRD_PARTY_NOTICES` at the repository root.
   That file is partial: the MIT and BSD components still need their notices (see its "Outstanding"
   section). **TO DECIDE:** whether root placement is right for these two files, or they should go
   in a `licenses/` folder, which needs your approval as a new top-level folder.
4. Confirm the upstream tag matches the module (diff against the tag). **TO CONFIRM.**
5. Confirm the notice reaches every distribution channel: the release archive, the container
   image if one is built, and any source bundle.
6. Re-run the licence scan (`~/go/bin/go-licenses csv ./cmd/gohorizon`) after any dependency
   change, and check that the MPL entry is still the only copyleft component.

## 5. Points for counsel

- Whether GoHorizon's Apache-2.0 `NOTICE` should list the MPL component, or whether a separate
  third-party file is preferred. **TO DECIDE.**
- Whether the source offer in §3.2 should be a written offer in the release, or a pointer to the
  public tag. The draft uses a pointer.
- Whether the commercial modules in the separate repository link the driver. If they do, the same
  obligations apply to them for the driver's files, and their EULA must not conflict with MPL §3.
  **TO CONFIRM.**
- The alternatives in `licence-provenance-audit.md` §3.1 are not recommended. Switching the driver
  would remove this obligation, but at a higher engineering risk.
