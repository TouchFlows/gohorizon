# Open-core assessment (Deliverable A)

> **Status note (refreshed 2026-12-04).** This audit was written before ADR 0016. Since then
> `max_attempts` is enforced with a dead-letter stream (ADR 0016, PR #9), the job contract is public in
> `pkg/jobs`, the Laravel adapter has a job publisher, and the repository is Apache-2.0 (PR #10). The
> rows in §3.1 and the findings in §5 that these changes affect are updated below and marked
> *(refreshed)*. The rest of the audit is unchanged.

Audit requested by `docs/HANDOFF-OPEN-CORE-ARCHITECTURE.md` §4. It classifies what exists and
changes nothing. Read with [phase-0-audit.md](phase-0-audit.md), which covers the execution-plane
gaps this document does not repeat, and with ADR 0015, which has since shipped a first native
handler.

## 0. Baseline and method

| Check | Command | Result |
|---|---|---|
| Build | `go build ./...` | exit 0 |
| Tests | `go test -count=1 ./...` | exit 0; 15 packages `ok`, none failed |
| Acceptance / browser | `GOHORIZON_E2E=1` suites | **not run here**; they run in CI |
| Dependency licences | `go list -m all` + licence files in the module cache | partial; see §5 |

Inspected: `cmd/`, `internal/**` (all packages and their imports, read with `go list`), `web/embed.go`,
`go.mod`, `LICENSE`, `README.md`, `PLAN.md`, `docs/adr/0001–0015` (ADR 0015 and the index), and
`docs/architecture/phase-0-audit.md`. Not read in full: ADR 0001–0008 and 0010–0014 beyond their
titles, `GOHORIZON-EXTENDED-AGENT-HANDOFF.md`, `docs/GoHorizon-Universal-Implementation-Handoff.md`.

Working tree at audit time: `README.md` and `internal/api/prometheus_test.go` were already modified,
and two handoff documents were untracked. None of them were touched.

## 1. Current architecture

Single Go module `github.com/gohorizon/gohorizon`, one binary (`cmd/gohorizon`) with `run`,
`validate` and `passwd` subcommands. The control plane is `internal/supervisor`, which acts as the
composition root.

| Package | Role | Imports from `internal/` |
|---|---|---|
| `cmd/gohorizon` | Entry point; builds handlers, auth store, router | api, auth, config, jobs, jobs/provider, supervisor, version |
| `internal/supervisor` | Orchestration: lock, fence, probes, sampling, pruning, loss record | adapter, audit, config, errtext, health, jobs, metrics, process, redis, telemetry, version |
| `internal/process` | Launches and adopts worker processes; SIGTERM→SIGKILL | none |
| `internal/adapter` | Runs `php artisan gohorizon:*` and validates JSON payloads | config, errtext |
| `internal/telemetry` | Reads the Laravel lifecycle event stream, dedupes, sinks to SQLite | errtext, metrics, redis |
| `internal/metrics` | SQLite history and rollups | none |
| `internal/redis` | Key namespace, client, lock, loss record, event stream, native job stream | none (leaf) |
| `internal/jobs` | Native job envelope (protocol v1) and runner | redis |
| `internal/jobs/provider` | The one native handler: `provider.fetch-and-store`, writes MariaDB | config, jobs |
| `internal/api` | HTTP router, Prometheus export, jobs/failed/capabilities endpoints, dashboard | adapter, audit, auth, health, metrics, telemetry, web |
| `internal/auth` | Local users, password hashing, sessions, CSRF | none |
| `internal/config` | YAML + `${VAR}` expansion, validation | auth |
| `internal/health`, `internal/audit`, `internal/errtext`, `internal/version` | Health, structured audit lines, error text, build version | health→adapter |
| `web/` | React dashboard, embedded into the binary via `web/embed.go` (`go:embed all:dist`, ADR 0008) | none |
| `packages/laravel` | PHP package: telemetry publisher, artisan commands, inspection | (PHP; no Go import) |

Dependency direction: the graph is acyclic. `redis` is a leaf, and every package that touches
Redis reaches it through `redis`. Only `supervisor` and `api` have wide fan-in. There is no
`pkg/` directory: nothing is importable from outside the module.

## 2. Existing extension and composition points

These already exist and are the candidates for commercial-module seams:

- `supervisor.WithHandlers(map[string]jobs.Handler)`: handlers are registered by name at the
  composition root (`cmd/gohorizon/main.go`). The commercial code does not need a new mechanism
  for this kind of hook.
- `api.NewRouter(service, log, api.WithAuth(store))`: options on the router.
- `config.Config` sections: `applications[].database`, `applications[].pipelines[]`,
  `server.auth`. A new section is a config addition, not a code change to existing sections.
- `jobs.Handler` / `jobs.HandlerFunc`: the public-shaped execution interface.

No extension point exists for the router's route table, the dashboard bundle, or the supervisor's
lifecycle hooks. Those would be new interfaces, and §6 asks whether they are needed.

## 3. Feature classification

Classification keys from the handoff: **Community**, **Commercial candidate**, **Shared
foundation**, **Uncertain**. "No code" means the handoff lists it but nothing in the repository
implements it.

### 3.1 Execution

| Capability | Classification | Current state | Evidence |
|---|---|---|---|
| PHP/Laravel worker supervision (launch, crash backoff, adoption, stop) | Community | Implemented, tested | `internal/process`, `internal/supervisor` |
| Single-supervisor lock, renewal, fence | Shared foundation | Implemented, tested; ADR 0004 assumes one pool | `internal/redis/lock.go`, `service.go` |
| Native job envelope (protocol v1, validated) | Shared foundation | Implemented, tested. **Public in `pkg/jobs` (refreshed).** | `pkg/jobs/envelope.go` |
| Native job runner: consumer group, bounded concurrency, claim of idle entries, ack after handler success, handled/discarded counts | Community | Implemented, tested | `internal/jobs/runner.go`, `runner_test.go` |
| Job submission (producers) | Shared foundation | **Partly implemented (refreshed).** PHP/Laravel publisher exists (`JobPublisher`), exercised by `tests/integration/jobs_test.go`. No Node.js or Go producer | `packages/laravel/src/Jobs/JobPublisher.php` |
| Pipeline config (`applications[].pipelines[]`) | Community | Implemented | `internal/config/config.go` |
| Retry policy | Community (handoff) | **Implemented (refreshed, ADR 0016).** `Limits.MaxAttempts` is enforced: after a handler failure the runner checks the delivery count and dead-letters the entry once the limit is reached. `0` means no limit. The per-attempt timeout (`TimeoutSeconds`) is enforced | `internal/jobs/runner.go` (≈L410) |
| Dead-letter / failed jobs: list, retry, delete | Community | Implemented for Laravel failed jobs via the adapter. **Dead-lettering of native jobs is implemented (refreshed):** an exhausted entry is copied, with its payload, to a dead-letter stream. Operator list, retry and delete actions for native dead letters are not verified in this refresh | `internal/jobs/runner.go`, `internal/redis/jobs.go`, `internal/api/failed_jobs.go` |
| Idempotency | Community | Implemented in the one sink: `INSERT … ON DUPLICATE KEY UPDATE idempotency_key = idempotency_key`. It relies on the application's own unique key (ADR 0015 item 2). The runner redelivers on handler error | `internal/jobs/provider/mysql.go` |
| Durable execution / recovery of abandoned work | Community | Implemented for the job stream (claim after `DefaultClaimIdle`). Not implemented for telemetry (`phase-0-audit.md` §4) | `runner.go` |
| Backpressure and bounded resources | Community | Partial: concurrency and batch are bounded; no provider-side rate or circuit policy | `runner.go` constants |
| Pipeline stages (fetch/process/persist) | — | **No code** beyond the single handler | — |

Note for the product owner: the handoff's "must remain" list for execution describes the target,
not the current code. Only the rows above marked *Implemented* are things that can be protected
today. The rest are roadmap, so they are not yet a licensing boundary.

### 3.2 Integration

| Capability | Classification | Current state | Evidence |
|---|---|---|---|
| Versioned, language-neutral job envelope | Shared foundation | Protocol v1 exists; only a Go consumer exists. It has no producer in any language | `envelope.go` |
| Public APIs and wire protocols | Shared foundation | HTTP API under `/api/v1`, Prometheus names, Redis keys, Laravel telemetry events, artisan JSON. **None are versioned as a public contract document** | `internal/api/router.go`, `internal/redis/keys.go` |
| PHP / Laravel SDK | Community | `packages/laravel`: telemetry publisher, console commands, inspection. Not a job SDK | `packages/laravel/src` |
| Node.js SDK | — | **No code** in this repository (`phase-0-audit.md`) | — |
| Go-native integration | Community | The `jobs` runner and `provider` handler | `internal/jobs` |
| Public extension interfaces | Uncertain | `jobs.Handler` and `WithHandlers` exist. Nothing is in a `pkg/` tree, and nothing outside the module can import them | — |

### 3.3 Operations

| Capability | Classification | Current state | Evidence |
|---|---|---|---|
| Basic operational dashboard | Community | Implemented (React, embedded) | `web/`, `web/embed.go` |
| Queue and worker visibility | Community | Implemented | `internal/adapter/queues.go`, `internal/api` |
| Execution history | Community | Implemented (SQLite jobs and buckets) | `internal/metrics/store.go` |
| Basic metrics and health endpoints | Community | Implemented | `internal/api/prometheus.go`, `internal/health` |
| Structured logging | Community | Implemented; `log/slog` in 19 files | — |
| OpenTelemetry | Community (handoff) | **Not implemented.** No OpenTelemetry dependency in `go.mod`, no `otel` reference in source | `go.mod` |
| Dead-letter handling and recovery tooling | Community | Implemented (see 3.1) | — |
| Authentication: local users, roles (`administrator`, `operator`, `viewer`), sessions, CSRF | **Uncertain** | Implemented, tested. The handoff does not say whether basic auth is Community or part of "advanced RBAC" | `internal/auth` |
| Structured audit lines | Community | Implemented as log lines (`internal/audit`); the store is not separate | `internal/audit/audit.go`, ADR 0010 |

### 3.4 Licensed Edition candidates

| Candidate | Classification | Current state |
|---|---|---|
| Fleet Management (multi-instance, cluster, inventory) | Commercial candidate | **No code.** The one-supervisor lock is the opposite assumption (ADR 0004) |
| Enterprise Access (advanced RBAC, SSO, org/team permissions, central identity) | Commercial candidate | **No code.** No OIDC, SAML or LDAP library in `go.mod`. Local roles only |
| Audit and Governance (compliance reporting, policy enforcement, admin history) | Commercial candidate | **No code** beyond the basic audit lines above |
| Advanced Analytics (cross-environment, capacity planning) | Commercial candidate | **No code.** `internal/metrics` is single-instance history |

None of the four has code to separate. The handoff asks for the boundary, not the features. That
is consistent with its §8.

## 4. Dependency map: third-party

Direct requirements from `go.mod`, with the licence observed in the module cache:

| Module | Used for | Licence (observed) |
|---|---|---|
| `github.com/go-chi/chi/v5` | HTTP router | MIT |
| `github.com/go-sql-driver/mysql` | MariaDB (provider handler) | **MPL-2.0** (file-level copyleft) |
| `github.com/redis/go-redis/v9` | Redis | not classified in this pass |
| `modernc.org/sqlite` | SQLite history | not classified in this pass (BSD family expected; to confirm) |
| `github.com/knadh/koanf/*` | Config loading | MIT |
| `github.com/go-viper/mapstructure/v2` | Config decoding | MIT |
| `filippo.io/edwards25519`, `github.com/google/uuid`, and other indirect modules | transitive | mixed; several not classified in this pass |

Frontend (`web/package.json`): React 19 and Vite 8 (direct), TypeScript 7. Licences not checked.

## 5. Licence and provenance findings

These are not implementation questions. They block the handoff's licensing plan as written.

1. ~~**The repository is not Apache-2.0.**~~ *(refreshed)* **Resolved.** The product owner authorised
   Apache-2.0 for the Community Edition. `LICENSE` is the Apache License 2.0 text (PR #10). The
   copyright assignment from the author to the company is authorised but not yet signed. See
   `licence-provenance-audit.md`.
2. **Contributor provenance is unknown.** No CLA and no DCO sign-off is recorded in the repository
   history reviewed. The handoff says to start with DCO. Whether earlier contributions can be
   relicensed is a legal question (handoff §6 says a separate audit is needed).
3. ~~**Dependency licence scan is incomplete.**~~ *(refreshed)* **Resolved for the shipped
   components.** `go-licenses` covers the 22 Go modules in the `cmd/gohorizon` build, `composer
   licenses` covers the 74 production PHP packages, and the npm lock covers the 3 production packages.
   The texts are in `licenses/` and listed in `THIRD_PARTY_NOTICES`. `go-sql-driver/mysql` is MPL-2.0,
   unmodified; its file-level obligations are in the G4 notice draft, which counsel has not reviewed.

## 6. Proposed module boundaries

The handoff's sketch (`modules/commercial/{fleet,access,audit,analytics}`) does not fit this repo as
it stands, for a Go-specific reason:

- Go's `internal/` rule means a separate module (or a separate repo) cannot import anything under
  `internal/`. *(refreshed)* The job envelope and handler contract are now in `pkg/jobs`, so that part
  has a public surface. The other core packages a commercial module would need (supervisor, router,
  auth seams) are still under `internal/`.
- Placing commercial code in `modules/commercial/` in this repo would put proprietary source under
  an Apache-2.0 or PolyForm-licensed tree, which contradicts the handoff's own separation.
- Empty `modules/commercial/*` directories would be the speculative placeholders the handoff §3C
  prohibits.

So the boundary is a public surface first, and a commercial location second. Options:

| Option | What it means | Cost | Recommendation |
|---|---|---|---|
| A. Public `pkg/` surface in this repo | Move or re-export `jobs` envelope, a router-extension interface, and a supervisor-option interface to `pkg/`. Commercial code lives in a separate repo and imports `pkg/` | Public API commitments (semver). Envelope move is a public-API change and needs approval (§7 of the handoff) | **Recommended**, once a commercial module has a concrete need |
| B. Build-tag module in this repo | `//go:build commercial` files under `internal/` | Proprietary source still in the public repo; breaks the "core never depends on commercial" check in practice | Reject |
| C. Keep as-is until a commercial feature is scheduled | No structural change; document the seams (§2) | None now | **Recommended for now**, with a dependency check added to CI |

## 7. Risks and unresolved questions

Product decisions, in priority order:

1. **Licence model**: Keep PolyForm Noncommercial, or move the community code to Apache-2.0 (with
   its consequences for commercial use and for existing contributors)? Everything in §3 depends
   on this answer.
2. **Is the handoff's execution list the Community contract?** Only some of it is implemented.
   Decide whether "must remain" means "must exist" (roadmap) or "is the current product" (today's code).
3. **Is basic auth Community or Enterprise?** Local users and three roles are in use now. Moving
   them would take away existing function, which the handoff forbids without approval.
4. **Multi-instance vs. single-supervisor.** The Fleet Management candidate contradicts ADR 0004's
   single-owner lock. Choosing it changes the core coordination design, not only the commercial layer.
5. **Public API commitments.** Option A in §6 makes the envelope and extension interfaces public.
   That needs a versioning policy first.
6. **Dashboard edition boundary.** The dashboard is embedded in the binary (ADR 0008). An
   edition-specific UI needs a build variant or a runtime plugin mechanism. The handoff's §3C
   argues against a plugin framework, so this probably means a build variant.

Technical risks:

- `internal/supervisor/service.go` is 1548 lines and is the composition root. Splitting it is the
  largest structural change in the handoff and carries the most regression risk. It should not
  be part of the first increment.
- `internal/process` contains PHP argv and adoption logic. ADR 0015 and `phase-0-audit.md` say a
  second runtime must not reuse that path. This matters only once a second runtime is built.
- Community Edition's "must not degrade" rule is currently untestable. No test asserts that the
  core builds with no commercial module present, because none exists. A CI check would be needed
  before any commercial code lands (see design doc §5).

## 8. Changes requiring product-owner decisions

- Licence model and whether to relicense existing code (§5.1, §7.1).
- Whether to add a public `pkg/` surface now or only when a commercial module needs it (§6).
- Whether basic auth and roles are Community (§7.3).
- Whether the handoff's execution list describes the current Community contract or the target (§3.1).
- A contributor provenance policy (DCO or CLA) before any relicensing (§5.2).

No code was changed in producing this document. The next step is the design (Deliverable B), which
is in `docs/architecture/open-core-design.md`.
