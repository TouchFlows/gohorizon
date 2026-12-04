# Licence and provenance audit

**Status: LICENSE changed to Apache-2.0 on 2026-12-04 by product-owner instruction, ahead of the
gates in §8.** Gates still open: G1 (signature of the copyright assignment, to be reviewed by a
lawyer; draft in `c1-cession-droits-auteur.fr.md`), G4 (MPL-2.0 notice; draft in `g4-mpl-notice.draft.md`), G8 (trademark policy).
G3, G6 and G7 closed on 2026-12-04. Gate G9 (DCO in
`CONTRIBUTING.md`) is partly met: the sign-off instruction is in place. File headers were not
changed; there were no per-file licence headers to update.

Inventory dated 2026-12-04. Licences are as stated by the scanner or the package's own licence
file or manifest. Nothing here is a legal opinion.

## 1. Scope

In scope: everything that ships in the Community artifacts.

- Go binary `cmd/gohorizon`, with the dashboard bundle embedded from `web/dist` (`web/embed.go`).
- The Laravel adapter `packages/laravel` (PHP library and its production Composer dependencies).
- The public contract `pkg/jobs` and the docs.

Out of scope for redistribution: `tests/`, `tests/fixtures/laravel-app`, `tests/browser`,
`web/node_modules` and dev-only tooling. These are recorded in §4 and §5 but not shipped.

## 2. Own-code provenance

| Item | Finding | Action | Owner |
|---|---|---|---|
| Copyright holder | `NOTICE` and `LICENSE-DECISION.md` say "TouchFlows". The author is a co-owner of TouchFlows, so the company is not yet shown to hold the copyright. | Assignment authorised by the product owner. Still to do: a written assignment (or exclusive licence) from the author to the company, covering all commits to date, signed. Check whether any other co-owner must consent. | Legal |
| Authorship | 76 human commits, all from one author. The author develops from a personal account inside the TouchFlows GitHub organisation. | Record that the account is personal and covered by the assignment above. Confirm no commit was made under a third party's identity. | Legal |
| Employment or contractor status | Not relevant when the author is a co-owner, provided the assignment in the row above is signed. | None beyond the assignment. | Legal |
| External contributors | None in `git log` authors. Dependabot made 5 manifest-bump commits. | Confirm no code was pasted from outside authors, including from issues or forums. | Maintainer |
| Copied third-party code | No copyright headers from other authors in tracked files. `pkg/jobs/envelope.go` carries only the project's own package comment. | Repeat the header scan before the change (§7). | Build agent |
| Repository history | Not checked for deleted files, force-pushes or imported history. | `git log --all` and any previous remote. | Maintainer |

**Gate G1:** the copyright assignment is signed and the holder is the company. Nothing in §8 can
close without it.

## 3. Go dependencies in the Community binary

Scanner: `go-licenses` v2, installed to `~/go/bin/go-licenses` (outside the repository; `go.mod` and
`go.sum` are unchanged). Command: `go-licenses csv ./cmd/gohorizon`. Exit status 0.

Result: 40 rows. 18 third-party modules are shipped, all with a recognised licence. The rest are
this repository's own packages, which the scanner reports as "Unknown" because the repository
`LICENSE` is not an SPDX licence it recognises. That is expected and not a finding.

| Module | Licence (scanner) | Note |
|---|---|---|
| `github.com/go-sql-driver/mysql` v1.11.0 | MPL-2.0 | File-level copyleft. See §3.1. |
| `github.com/redis/go-redis/v9` v9.24.0 | BSD-2-Clause | |
| `github.com/google/uuid` v1.6.0 | BSD-3-Clause | |
| `github.com/remyoudompheng/bigfft` | BSD-3-Clause | |
| `filippo.io/edwards25519` v1.2.0 | BSD-3-Clause | |
| `golang.org/x/sys` v0.50.0 | BSD-3-Clause | |
| `modernc.org/sqlite` v1.63.0 | BSD-3-Clause | SQLite is public domain; the Go port is BSD-3. |
| `modernc.org/libc` v1.80.1, `mathutil`, `memory` | BSD-3-Clause | `libc` ships non-Go assembly; the scanner could not inspect it. Review its notices. |
| `go.yaml.in/yaml/v3` v3.0.5 | MIT (scanner) | The package README says "MIT and Apache". **Decided by the product owner: MIT.** |
| `github.com/go-chi/chi/v5`, `go-viper/mapstructure/v2`, `knadh/koanf` (four modules), `mitchellh/copystructure`, `mitchellh/reflectwalk`, `cespare/xxhash/v2`, `dustin/go-humanize`, `go.uber.org/atomic` | MIT | |

Correction (2026-12-04): `ncruces/go-strftime` and `mattn/go-isatty` were listed here earlier. They are not in
the `cmd/gohorizon` build (`go list -deps`), so they are not shipped.

Not shipped, and not in the `cmd/` build: `github.com/hashicorp/golang-lru/v2` (MPL-2.0), reached
from `internal/metrics` in the module graph; and test modules such as `testify`, `ginkgo`, `gomega`,
`go-spew`, `go-difflib`, `kr/pretty`, `kr/text`, `gopkg.in/check.v1` and `gopkg.in/yaml.v3`. The
`golang-lru` is not compiled on any tested platform (G3 closed). `go mod why` reports a path to it
through `internal/metrics` and `modernc.org/sqlite`, but `go mod why` ignores build constraints, so
that path is not built.

### 3.1 MySQL driver: are there alternatives?

The driver is used in one place: `internal/jobs/provider/mysql.go`, which opens the application's
database for the MySQL sink. The provider's own callers are `cmd/gohorizon/main.go` through
`provider.NewHandlers`. Nothing else in the tree imports `go-sql-driver/mysql`.

Candidates checked (module contents read from the module cache):

| Option | Licence | Status | Fit |
|---|---|---|---|
| Keep `go-sql-driver/mysql` v1.11.0 | MPL-2.0 | Maintained, the de facto standard | Drop-in. No change to the sink. |
| `github.com/ziutek/mymysql` v1.5.4 | BSD-3-Clause | Last release 2015-01-09 | Has a `database/sql` driver, but unmaintained. Not recommended for a production sink. |
| `github.com/go-mysql-org/go-mysql` v1.17.0 | MIT | Released 2026-12-01 | A protocol library with a low-level `client` API (`Connect`, `Execute`), not `database/sql`. The sink would need rewriting: pooling, prepared statements, parseTime and timeouts. It also pulls in its own dependency tree (for example zap). |

**Assessment.** MPL-2.0 does not force a change. It is file-level copyleft: it applies to the
driver's own files, not to GoHorizon, and it allows the driver to be linked into an Apache-2.0
binary. Our obligations while the driver is unmodified are to keep its licence text and notice with
the binary, and to make the driver's source available. Module source is public, and the binary
notice can point to it. Switching drivers would move a working, widely reviewed insert path to an
unmaintained driver or to a rewritten sink, which is a larger risk than the licence.

**Recommendation:** keep `go-sql-driver/mysql` and record the MPL-2.0 obligations in the notices
(G4). Revisit only if we need to modify the driver's files, because MPL then requires publishing
those modified files.

## 4. Frontend (`web/`)

Scanner: none installed. Production dependencies were read from `web/package-lock.json`
(`dev` flag false). Result: three packages, all MIT: `react`, `react-dom`, `scheduler`.

The other 115 lock entries are dev-only, including 12 MPL-2.0 entries (`lightningcss` and its
platform packages), ISC (`picocolors`), BSD-3-Clause (`source-map-js`) and 0BSD (`tslib`). They
are build tooling and are not redistributed.

**Gate G6:** the embedded `web/dist` bundle is still to be inspected for licence banners and for any
MPL code. Run the frontend build, then search the bundle.

## 5. PHP (`packages/laravel`)

Scanner: `composer licenses --no-dev -f json` (built in). Exit status 0. Result: 74 production
packages. 67 MIT, 4 BSD-3-Clause, 1 Apache-2.0 (`phpoption/phpoption`), and 2 dual-licensed
packages.

- **Dual-licensed:** `nette/schema` v1.4.0 and `nette/utils` v4.1.6 are `BSD-3-Clause,
  GPL-2.0-only, GPL-3.0-only`. They are production packages: `league/config` requires
  `nette/schema`, which requires `nette/utils`. Any application that installs the adapter gets them.
  **Decided by the product owner: BSD-3-Clause.**
- The adapter's `composer.json` declares `PolyForm-Noncommercial-1.0.0`. It must change with the
  licence decision (G10).
- `vendor/` is not redistributed by the package.

**Gate G5:** closed. The product owner chose BSD-3-Clause for both Nette packages.

## 6. Documentation and naming

- `open-core-design.md` §6.1 claims CC BY 4.0 for documentation. No document states it yet. Add the
  statement only with the licence change.
- No trademark policy exists for "GoHorizon" or its logo. Draft one before the licence change
  (G8).
- Until the change, use "source-available" for the project, as `LICENSE-DECISION.md` requires.

## 7. Verification method

Each check must be read by exit status, not by eye.

1. Go: `~/go/bin/go-licenses csv ./cmd/gohorizon` (done, §3).
2. Frontend: production dependencies from `web/package-lock.json` (done, §4). Bundle inspection
   still to do (G6).
3. PHP: `composer licenses --no-dev -f json` from `packages/laravel` (done, §5).
4. Header scan of tracked source for copyright or licence lines from anyone other than the
   copyright holder. Repeat before G10.
5. `git log --all --format='%an <%ae>' | sort -u` and the same for any previous remote (G7).

## 8. Gate items, in order

| # | Gate | State | Done when |
|---|---|---|---|
| G1 | Copyright assignment to the company, and check for other co-owners' consent (§2) | Authorised by product owner; signature pending | Signed assignment, held by legal |
| G2 | Scanner run over Go, npm and Composer, matched against §3 to §5 | Done for Go, PHP and npm production | Repeat before G10 |
| G3 | `golang-lru` and `gopkg.in/yaml.v3` status settled (§3) | Closed 2026-12-04: neither is compiled into any package on linux/amd64, darwin/arm64, windows/amd64 or linux/arm64, tests included | Done |
| G4 | MPL-2.0 driver notice: licence text and source pointer in the binary's notices (§3.1) | Placed: `licenses/MPL-2.0.txt`, `THIRD_PARTY_NOTICES` at the root, and the texts for all 22 Go, 3 npm and 74 PHP production packages under `licenses/`. Counsel review open. | Counsel reviews the draft and the file set |
| G5 | Nette option (§5): BSD-3-Clause. `go.yaml` option (§3): MIT. | Closed by product owner decision | Done |
| G6 | Frontend bundle inspected (§4) | Closed 2026-12-04 for copyleft strings: no MPL, Mozilla or other licence text in `web/dist`. The bundle is minified with no licence banners and no source map, so the attribution for React and scheduler rests on the lock file. | Done |
| G7 | Repository history reviewed (§2) | Closed 2026-12-04: one root commit (`ec2186a`), so no grafted or imported history. All refs: 276 commits by the author, 11 by Dependabot, no tags, one remote (`origin`). This covers the clone only, not any history on GitHub that is not fetched. | Done |
| G8 | Trademark policy drafted (§6) | Draft prepared (`c2-trademark-policy.draft.md`); clearance search, adoption and counsel review open | Policy adopted by product owner after clearance and counsel review |
| G9 | DCO sign-off added to `CONTRIBUTING.md` | Done in working tree; not committed | Merged |
| G10 | `LICENSE`, `NOTICE`, `README.md`, `CONTRIBUTING.md`, `composer.json` changed | Done in working tree; not committed; `grep` for PolyForm in these files returns no hits | Reviewed commit |

Only after G1 to G10 may `LICENSE` change.

## 9. Changes made at the licence change

- `LICENSE`: replaced with the Apache-2.0 text, copied verbatim from the module cache
  (`github.com/google/pprof`, 202 lines).
- `NOTICE`: "Required Notice" line removed; Apache-2.0 notice.
- `README.md`: licence section and intro rewritten; sponsorship section and badges removed.
- `CONTRIBUTING.md`: Apache-2.0 and DCO sign-off.
- `packages/laravel/composer.json`: `Apache-2.0` (file parses as JSON).
- `REPOSITORY-METADATA.md`: description and funding section updated.
- `.github/FUNDING.yml`: removed.
- `docs/LICENSE-DECISION.md`: current decision recorded; PolyForm kept as history.
- Not changed: `docs/architecture/open-core-assessment.md` and `phase-0-audit.md`, which are dated
  snapshots that describe PolyForm as the state at their date.

## 10. Out of scope

- Whether `pkg/*` takes a different licence from the core.
- The commercial model (`open-core-design.md` §6.1), a product decision recorded there.
- Patent and export-control review.
