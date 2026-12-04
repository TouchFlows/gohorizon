# Open-core design (Deliverable B)

Proposal only. Nothing here is implemented. It depends on the decisions in
[open-core-assessment.md](open-core-assessment.md) §8, above all the licence model. Its
structure follows the handoff §3 principles: a clean core, explicit boundaries, no speculative
abstraction, no edition checks in the execution path.

## 1. Community Edition architecture

The Community Edition is this repository as it is today: one binary (`cmd/gohorizon`), with the
supervisor as composition root, the Redis coordination and telemetry planes, the native job
runner, the SQLite history, the HTTP API and the embedded dashboard. It has no imports of any
commercial code, because none exists.

```
cmd/gohorizon  (composition root: builds handlers, auth store, router)
   │
   ├── internal/supervisor ──► process, adapter, telemetry, jobs, metrics, health, audit
   │        │
   │        └──► redis  (leaf: keys, lock, loss record, streams)
   ├── internal/api  ──► adapter, auth, health, metrics, telemetry, audit, web
   └── internal/config
```

Rules that already hold and should keep holding:

- `internal/redis` imports nothing internal. Key ownership stays there.
- The execution path (`internal/jobs`, `internal/process`, `internal/supervisor`) never reads an
  edition, a licence or an account. Handoff §3A and §3D.
- The API is not in the per-job path. The runner executes handlers in-process (ADR 0015 item 3).

## 2. Commercial module integration model

### 2.1 Where commercial code lives

Commercial code lives **outside this repository**, in a private repository, and imports only
public packages from this one. A separate binary, `cmd/gohorizon-enterprise` in that private
repository, composes the Community core with the commercial modules. The Community binary never
imports them, and the core's `go.mod` never lists them.

This matches the handoff's "must not require a fork": the commercial repository depends on a
released version of the core, and does not copy its source.

### 2.2 The seams that exist now

| Seam | Type | Commercial use |
|---|---|---|
| `jobs.Handler` / `jobs.HandlerFunc` | interface, `internal/jobs` | Commercial job handlers, registered through `supervisor.WithHandlers` |
| `supervisor.WithHandlers(map[string]jobs.Handler)` | option | Composition hook, already used by `cmd/gohorizon/main.go` |
| `api.NewRouter(..., api.WithAuth(store))` | option | Auth substitution (e.g. SSO front end) would need a new option; see §3 |
| `config.Config` sections | YAML schema | A new section for each commercial module, validated in its own package |

### 2.3 Seams that do not exist and are not proposed yet

- A router-extension option (commercial HTTP pages). Needed only when a commercial module has a
  page. Proposed shape, when needed: `api.WithRoutes(func(chi.Router))`. Not added now.
- A supervisor lifecycle hook (start/stop of a commercial background component). Needed only for a
  commercial background job. The fence already stops the managers; a hook would have to respect
  it. Not added now.
- A pluggable authentication provider beyond `auth.Store`. Needed only for SSO. Not added now.

Each would be a new public interface. Each needs a real consumer first (handoff §3C).

## 3. Core interfaces

### 3.1 Public surface (proposed, not created)

Go's `internal/` rule means the commercial repository cannot import any of the packages above.
A public surface is therefore a precondition for any commercial code. Proposed, in the order the
commercial repository would need them:

1. `pkg/jobs` — the envelope (`Envelope`, `Limits`, `Decode`, protocol v1) and the `Handler` and
   `HandlerFunc` types. **Done** (ADR 0016): one package, not `pkg/protocol` plus `pkg/jobs`, because
   the envelope and the handler are one contract with one consumer boundary.
2. The `WithHandlers` option stays in `internal/supervisor` for now. A licensed module reaches it
   through the composition root in its own binary, which is the seam §2.2 describes. It is not
   exported until a module needs it.

Not proposed: a public `pkg/process`, `pkg/redis`, `pkg/supervisor` wholesale. The internal
packages keep their current shape.

### 3.2 Versioning

Public packages would follow semantic versioning from their first release. Until a versioning
policy is written and approved, nothing is moved. This is a product decision (assessment §7.5).

## 4. Dependency direction

```
commercial (private repo) ──► pkg/* (public, Apache-2.0)
                                ▲
core: internal/* ──────────────┘  (core implements pkg/*; core never imports commercial)
```

The core depends on nothing commercial, and the commercial repository depends on the core only
through `pkg/*`. The direction is one-way, enforced by where the code lives.

## 5. Build and distribution

- **Community**: built from this repository, `go build ./cmd/gohorizon`. Its dashboard bundle is
  committed under `web/dist` (ADR 0008) and embedded by `web/embed.go`, so a clean clone builds
  with no Node.
- **Commercial**: built in the private repository from a pinned core version. Its dashboard, if
  it has one, is a separate bundle that the enterprise binary serves on its own routes. The
  Community bundle is not forked.
- **Guard**: when the first commercial module exists, CI adds one check in this repository: the
  core's dependency list must not include the commercial module path. For example,
  `go list -deps ./cmd/gohorizon | grep -c 'gohorizon-enterprise'` must print `0`, and the step must
  check the exit status, not the output text. **Not added now**; there is nothing to guard yet, and
  the CI change is a workflow edit that needs approval.

## 6. Licensing boundary and commercial model

**Status: approved in principle by the product owner. Apache-2.0 in effect since 2026-12-04. C1
authorised, instrument not yet signed. C3 accepted. C2 open.** The Community target (Apache-2.0) is authorised. The product owner makes all
licence decisions.

### 6.1 Model

| Part | Where | Licence | Notes |
|---|---|---|---|
| Community core (`internal/*`, `cmd/*`, `web/`) | this repository | Apache-2.0 | In effect. Open items: C1 signature, G3, G4, G6, G7. |
| Public SDKs and contract (`pkg/*`) | this repository | Apache-2.0 | Needed so commercial code and third-party SDKs can depend on it. |
| Documentation | this repository | CC BY 4.0 | Third-party material excepted. |
| Name and logo | n/a | Trademark policy | Keeps the name with the maintainer even though code is forkable. |
| Commercial modules (fleet, enterprise identity, governance, analytics) | private repository | Proprietary commercial EULA, annual subscription | Depend on `pkg/*` only. Licence key verified inside the module at composition time, never in the core. |

The Community Edition is the complete execution plane and stays Apache-2.0. The commercial
modules sell the management plane. Under Apache-2.0 anyone may fork and run the Community code
commercially. That is accepted: the core is meant to be production-grade (handoff §2), and the
commercial value is the separately licensed management plane and support, not gated core features.

### 6.1a What the model protects, and what it does not

Protects:
- The commercial modules. They are closed, in a private repository, and depend only on `pkg/*`, so
  there is nothing in them to fork.
- Commercialisation. Subscriptions, licence keys and the EULA apply to the commercial modules, and
  the core never checks a licence.
- The name, if the trademark policy (C2) is in place.

Does not protect:
- The Community code itself. Anyone may fork it under Apache-2.0 and run or sell it, including a
  cloud provider hosting it as a service. This is the residual risk of Apache-2.0. Accepted because
  the commercial case is the management plane, not gated core features.
- Against a competitor building their own management plane on `pkg/*`. The mitigation is that
  `pkg/*` stays the minimal contract, and the fleet, identity and governance features stay private
  (handoff §2).

Conditions for approval:
- **C1 (blocking; authorised by the product owner, signature pending):** the author assigns
  copyright in the existing code to the company, in writing, before `LICENSE` changes. The company cannot license the commercial modules or grant Apache-2.0
  on code it does not own. Check whether any other co-owner must consent.
- **C2:** a trademark policy for "GoHorizon" and the logo, before the licence change.
- **C3 (accepted):** the residual fork and hosting risk in this section is accepted by the product
  owner. The AGPL-3.0 alternative (§6.3) is not pursued.

### 6.2 Contributions

- Use DCO sign-off for future contributions to this repository. No CLA now.
- DCO does not cover past contributions. Current history shows one human author (76 commits), so
  the provenance audit is about the copyright holder and the employer, not third parties.
- A CLA becomes necessary only if the maintainer later wants to relicense the core itself. This
  model does not need that.

### 6.3 Alternatives considered

| Option | Why not |
|---|---|
| Fair Source / BSL on the core | Conflicts with the Apache-2.0 target and with handoff §6. |
| AGPL-3.0 core with a commercial exception | Network copyleft deters the same enterprises the commercial modules target, and adds review cost. |
| Apache core plus a commercial dual licence on the core | Needs a CLA over all contributions and gives up nothing the proprietary modules do not already hold. Revisit only if a buyer requires it. |
| PolyForm Noncommercial (current) | Superseded by the Apache-2.0 authorisation. Kept in `LICENSE-DECISION.md` as history. |

### 6.4 Core boundary rules

The licence boundary is the module boundary, which is why commercial code stays out of this tree.
Neither side exists yet.

- **Public `pkg/*`**: Apache-2.0, as above.
- **MPL-2.0 driver**: `go-sql-driver/mysql` is compiled into the Community binary. MPL-2.0 is
  file-level copyleft: its own files stay MPL, and no commercial module may move that handler
  without checking MPL's terms first.
- **Dual-licensed dependencies**: where a dependency offers a choice (for example nette/schema,
  GPL or BSD-3), the product owner decides which option applies. The provenance audit records the
options and a proposal, not a decision.
- **Dev-only copyleft** (for example `lightningcss`, MPL-2.0, Vite build tooling) is not
  redistributed and is recorded but does not affect the licence of the shipped artifact.

No licence checks are added to the core. The handoff's §3A forbids them in execution paths, and
the boundary is enforced by build composition rather than by a runtime flag.

## 7. Phased plan (each phase waits for approval)

| Phase | Work | Changes behaviour or public API? | Needs |
|---|---|---|---|
| 0 (this assessment) | Deliverables A and B | No | Review of both documents |
| 1 | Decide licence model; decide whether `Limits.MaxAttempts` is enforced (§3.1 of the assessment) | Enforcement changes job semantics | Done: enforced, ADR 0016 (licence model still open) |
| 2 | Add the dependency guard (§5) to CI once a commercial path exists | CI only | Approval of a workflow change |
| 3 | Public `pkg/jobs` (§3.1) | Public API | Done (ADR 0016); versioning policy still to write |
| 4 | Router, lifecycle or auth seams (§2.3), each with its first consumer | Public API | A concrete commercial feature |
| 5 | Split `internal/supervisor` (1548 lines) | Internal only | Only if a measured need appears; regression risk is the largest in this plan |

Phase 1 and the licence decision block the others. Phases 3 onward should not start until the
licence and provenance questions are answered.

## 8. Verification for later phases (handoff Deliverable D)

Required before any phase after 0 is called done. None of it is run for this document:

- Full test suite: `go test -count=1 ./...`, exit status checked. Acceptance suites with
  `GOHORIZON_E2E=1` in CI.
- Build of the Community binary with no commercial path present.
- Dependency analysis: `go list -deps` diff before and after, and the licence scan from
  assessment §5.3, run with a proper tool.
- Before/after package structure, as a diff of `go list ./...`.
- A list of public-API and persisted-data changes, with the approval each one needed.

## 10. Language-neutral job contract (proposed; reconciled 2026-12-04)

This section responds to the review that asked for the cross-language contract to be a first-class
concern. It describes what the code does today, what is undefined, and what needs a decision. It
changes no code and no public wire format.

### 10.1 What exists

| Element | State | Evidence |
|---|---|---|
| Envelope, protocol v1 | Implemented, public | `pkg/jobs/envelope.go`; `Version = 1` |
| Producer, PHP/Laravel | Implemented | `packages/laravel/src/Jobs/JobPublisher.php`, `ProtocolVersion = 1`; integration test `tests/integration/jobs_test.go` |
| Consumer and handler, Go | Implemented; one native handler (provider sink) | `internal/jobs/runner.go`, `internal/jobs/provider/mysql.go` |
| Producer, Node.js or Go | Not implemented. No SDK | — |
| Wire-contract document for other languages | Not written. The Go type and the PHP publisher are the only specification | — |

The envelope fields are `protocol_version`, `job_id`, `application`, `pipeline`, `handler`,
`idempotency_key`, `payload` (raw JSON, at most 1 MiB), `limits` (`timeout_seconds`, `max_attempts`)
and an optional `trace_id`. A reader refuses any `protocol_version` other than 1.

### 10.2 Delivery semantics (as implemented)

- **At-least-once.** A delivery is acknowledged only after the handler's write returns. A crash
  before the acknowledgement causes redelivery to the same handler.
- **Idempotency is the application's responsibility.** The one sink relies on the application's own
  unique key (`INSERT … ON DUPLICATE KEY UPDATE`). GoHorizon keeps no ledger of effects (ADR 0015,
  item 2). A handler that is not idempotent can run twice.
- **Retry is bounded.** After a handler failure the runner checks the delivery count. Once it reaches
  `limits.max_attempts` (0 means no limit), the entry is copied with its payload to a dead-letter
  stream and acknowledged (ADR 0016).
- **Unroutable entries are not retried.** An entry for an unknown application, or for a handler no
  one registered, is acknowledged and counted, because a redelivery cannot fix it (ADR 0015).
- **Abandoned work is reclaimed** after `DefaultClaimIdle`.

### 10.3 Gaps the cross-language design must close

1. **Authentication of producers.** A producer writes to a Redis stream with the same Redis
   credentials the operator configures for the service. There is no per-application or per-producer
   ACL. Any client with those credentials can publish to any application's pipeline. Application
   namespacing is by key prefix only (`gohorizon:{application}:{environment}:…`), which is an organisation of keys,
   not an isolation boundary.
2. **Tenant isolation between independent applications.** Follows from (1). Needs a decision on
   whether isolation is by Redis ACL per application, by a separate producer API, or accepted as a
   trusted-network assumption for Community.
3. **A written wire contract.** Field types, size and key limits, error handling on a rejected
   envelope, and the Redis stream and group names a producer must use. Currently this exists only
   in code and in the PHP publisher.
4. **Compatibility policy.** `protocol_version` is an integer that the reader accepts only if equal to
   its own. This is safe but not a compatibility story. A v2 requires a Go release first. The policy
   for additive fields, deprecation and the minimum supported reader version is not written.
5. **Acknowledgement and failure from a non-PHP producer.** A Node.js or Go producer has no
   reference publisher. Its behaviour on Redis failure, on a duplicate `job_id`, and on oversize
   payloads is undefined.
6. **Result reporting.** There is no way for a producer to learn the outcome of a job except by
   inspecting history. Whether results should be returned, polled or not exposed is undecided.

### 10.4 Proposed sequence (each step waits for approval)

| Step | Work | Public change? | Needs |
|---|---|---|---|
| A | Write `docs/architecture/job-wire-contract.md`: the v1 contract as implemented, with the semantics in §10.2 and the gaps in §10.3 marked | Documentation only | Review |
| B | Decide producer authentication (item 1) and compatibility policy (item 4) | Decision only | Product owner |
| C | Add a conformance test suite that any producer can run against a running service, using the PHP publisher as the first client | Test only | Approval of the suite's location |
| D | Node.js producer, against the contract in step A | New SDK | A concrete Node.js consumer |

No step changes the execution architecture. Step C is what would show whether a second language can
produce work correctly.

### 10.5 Commercial management services

A commercial management service consumes only public interfaces: `pkg/jobs`, the wire contract (step
A) and the documented HTTP API. It does not import `internal/`. It may read health, history and
metrics from the Community service, and it may not write to a pipeline's stream except through a
documented producer path. The Community core never imports the commercial service, and the dependency
guard in §5 applies when the first commercial module exists.

### 10.6 Execution plane and management plane

- **Execution plane (Community):** job submission, queues, workers, retry, dead-lettering, recovery,
  the local dashboard, the health and metrics endpoints.
- **Management plane (commercial, when built):** fleet inventory across independent installations,
  central identity and organisation permissions, cross-environment analytics, governance reporting.

Local authentication and the three existing roles stay in Community (ADRs 0009 and 0010). Basic
single-instance metrics stay in Community. Cross-environment analytics do not.

### 10.7 Questions for the product owner

1. Is the producer ACL in §10.3 (item 1) required for Community, or is a trusted-network assumption
   acceptable for the first release?
2. Is protocol v1 the public contract that external producers may rely on from now on?
3. Should results be exposed to producers, and if so by which mechanism?

## 9. Not decided here

- Whether the commercial model in §6.1 is approved.
- Whether existing code is relicensed to Apache-2.0 (depends on the provenance audit).
- Contributor provenance (DCO or CLA).
- Whether basic auth and roles are Community or commercial.
- Whether the handoff's execution list is the Community contract or a target.
- Whether a Fleet Management module would replace ADR 0004's single-owner lock. That is a core
  coordination change, not a commercial add-on.
