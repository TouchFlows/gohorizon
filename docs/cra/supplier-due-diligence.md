# Third-party component due diligence record

**Status:** draft record for pre-launch preparation. Not legal advice. Legal review is open.

This record covers third-party components and services delivered with or needed by the
future GoHorizon commercial enterprise edition. It supports the risk assessment and the
technical documentation. It does not claim that every supplier is secure or compliant.

## 1. Components in the product

| Component | Where recorded | Licence | Due diligence | State |
|---|---|---|---|---|
| Go modules compiled into the GoHorizon binary | `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES`, `licenses/go/` | See `THIRD_PARTY_NOTICES` | Public source, pinned versions, lock file, SBOM entry | Recorded; CI and scheduled vulnerability audits added |
| npm production packages in the dashboard bundle | `web/package-lock.json`, `THIRD_PARTY_NOTICES`, `licenses/npm/` | MIT (React, React DOM, scheduler) | Public source, pinned lock file, SBOM entry | Recorded; CI and scheduled vulnerability audits added |
| PHP production packages in `gohorizon/laravel` | `packages/laravel/composer.json`, `packages/laravel/composer.lock` (generated), `THIRD_PARTY_NOTICES`, `licenses/php/` | See `THIRD_PARTY_NOTICES` | Public source, generated lock file, SBOM entry | Recorded; lock file is gitignored; CI and scheduled vulnerability audits added |
| `go-sql-driver/mysql` | `docs/architecture/licence-provenance-audit.md` section 3.1 | MPL-2.0 | Public source, unmodified; notice drafted; counsel review open | **OPEN (legal)** |
| Commercial enterprise service | Private repository | Proprietary EULA | Separate component to assess before sale | **OPEN (engineering/legal)** |

## 2. Required services and platforms

| Service or platform | Used for | Due diligence | State |
|---|---|---|---|
| Customer-managed Redis | Queue transport and coordination | Operator duty; document secure configuration in Annex II | Drafted |
| Customer-managed PHP and Laravel application | Worker supervision and integration | Operator prerequisite; version checks in capability descriptor | Recorded |
| Customer-managed database (MySQL/MariaDB) | Native job sink | Operator duty; least-privilege credentials in deployment guide | Documented |
| OVH servers | Hosting for out-of-scope SaaS only, not for customer self-hosting | Not part of the commercial edition delivery | Out of scope |

## 3. Checks for each commercial release

- [ ] SBOM generated and stored with the release.
- [ ] `THIRD_PARTY_NOTICES` and `licenses/` match the SBOM dependencies.
- [ ] Known vulnerability check run for Go, npm and PHP components.
- [ ] New or changed components reviewed for licence and maintenance risk.
- [ ] Supplier or component issue raised in the risk assessment when needed.
- [ ] Counsel review for notices still open.

## 4. Open items

- **OPEN (engineering):** assess the commercial enterprise service before launch.
- **OPEN (legal):** review third-party notices and MPL-2.0 notice text.
