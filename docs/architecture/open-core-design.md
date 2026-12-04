# Open-core design (Deliverable B, revision 2)

**Status: design only. Nothing here is implemented, and no structural code change is authorised.**
Each phase in §7 waits for product-owner review and explicit approval. The selected integration model
(§2.2) is the approved architectural direction, confirmed by the product owner. Everything else
marked *proposed* is future work.

The design depends on [open-core-assessment.md](open-core-assessment.md) and on ADRs 0004, 0009, 0010,
0011, 0014, 0015 and 0016. Its structure follows the handoff §3 principles: a clean core, explicit
boundaries, no speculative abstraction, no edition checks in the execution path.

## 0. What changed in revision 2

- §2 selects a commercial integration model (Option A, a separate management service) and sets aside the
  combined-binary proposal of revision 1. Option B is evaluated, not chosen.
- §2.4 gives the corrected dependency and deployment diagrams.
- §3 lists the public interfaces the selected model needs.
- §6 and §9 separate the current repository licence, the author's copyright, the company's rights and the
  intended commercial arrangement. They no longer describe the Apache-2.0 relicensing as undecided.
- §10 extends the language-neutral contract: authentication and authorisation, the trusted-network
  assumption, compatibility, duplicate submission, dead-letter transfer and crash recovery, and results.
- §11 lists the unresolved decisions.

## 1. Community Edition architecture

The Community Edition is this repository as it is today: one binary (`cmd/gohorizon`), with the
supervisor as composition root, the Redis coordination and telemetry planes, the native job runner, the
SQLite history, the HTTP API and the embedded dashboard. It imports no commercial code, because none
exists.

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
- The execution path (`internal/jobs`, `internal/process`, `internal/supervisor`) never reads an edition,
  a licence or an account (handoff §3A and §3D).
- The API is not in the per-job path. The runner executes handlers in-process (ADR 0015, item 3).
- The Community Edition keeps local authentication, the administrator, operator and viewer roles, and
  CSRF protection (ADRs 0009, 0010, 0011). They are not a commercial feature.

## 2. Commercial integration model

### 2.1 Options considered

Revision 1 proposed a private `cmd/gohorizon-enterprise` binary that composes the Community core and
commercial modules. Go's `internal/` rule blocks that without new public packages: the supervisor,
runner, router and API all live under `internal/`, and `pkg/jobs` exposes only the envelope and handler
types. Two options remain.

| | Option A: separate management service | Option B: embeddable Enterprise distribution |
|---|---|---|
| Shape | A separate process in a private repository. It talks to one or more Community instances through their documented HTTP API and Redis contracts | A private `main` imports a public composition API that builds and extends the Community service in-process |
| Public surface needed | A versioned HTTP API contract, a machine-authentication scheme, and `pkg/jobs` (done) | A composition API exposing the supervisor, router, auth store, config and runner: most of `internal/` |
| Semver burden | The HTTP contract and `pkg/jobs` | Every exposed composition type, on every release |
| Multi-instance fleet | Natural: one manager, many unchanged instances | Awkward: commercial code runs inside each instance's process |
| Community execution | Untouched. The manager is not in the job path | Commercial code shares the execution process |
| Failure isolation | A manager outage stops no job | A commercial bug can stop a worker |
| Licence boundary | Enforced by the network protocol | Enforced by build composition, which must be kept honest |
| Cost now | An HTTP contract and a machine-auth decision | An exposed composition surface in this repository |

**Evaluation.** Option B is needed only for a commercial feature that must run inside the execution
process, for example a commercial job handler with access to internal state. None of the candidate
features (fleet, identity, governance, analytics) has that requirement. They read state and issue
operator actions, which the HTTP API already exposes or can expose.

### 2.2 Selected model: Option A (confirmed by the product owner)

The commercial management service is a separate process in a private repository. It integrates with
Community only through documented public contracts, and it imports no Go package from this repository.

Reasons: it leaves the execution plane unchanged (§8), it needs no exported Go package beyond `pkg/jobs`,
it isolates failures, and it fits multi-instance fleet management, which is the commercial target
(handoff §6).

**Positioning.** GoHorizon Community is a language-neutral execution platform. GoHorizon Enterprise is the
control centre for an organisation that runs that platform across applications, environments and
infrastructure. Enterprise is not a special edition of the worker engine. A customer adopts Community without
commercial terms, and pays for the operational capabilities that matter as the deployment grows. Because the
core is not tied to one framework, GoHorizon does not need to replace each framework's own worker to be useful.
This is the reason Option A was chosen over an embeddable Enterprise build (reviewer feedback, 2026-12-04).

Option B is reconsidered only when a concrete commercial feature needs in-process execution (§7).

### 2.3 Where commercial code lives

Commercial code lives outside this repository. The Community repository never lists a commercial module
in its `go.mod`. The commercial service depends on Community only through its public contracts.

### 2.4 Corrected dependency and deployment diagrams

Compile-time dependency:

```
Community repository (this one)               Private management repository
───────────────────────────────               ────────────────────────────
cmd/gohorizon                                  gohorizon-management (separate binary)
  ├─ internal/*   (not importable from outside)  ├─ imports pkg/jobs, only if it needs the envelope
  └─ pkg/jobs     (public, Apache-2.0)           └─ calls the Community HTTP API over the network
                                                    (no Go import of any internal/* package)
```

Run-time topology:

```
Producers                       Redis (one per environment)                 Community instance
PHP  JobPublisher  (done)  ──XADD──► gohorizon:{app}:{env}:jobs:{pipeline} ◄──claim/ack──  gohorizon
Node.js, Go        (not built)                                                              │
                                                                                            ├─► app database (MySQL sink)
                                                                                            │
                                                                       HTTP /api/v1 ◄───────┘
                                                                       (session + CSRF today)
                                                                                 ▲
                                                gohorizon-management ────────────┘
                                                (one for many instances; machine auth to be decided, §3.1)
```

A Community instance runs with no management service present. The management service is not in the job
path.

### 2.5 Seams that exist now

| Seam | Type | Use under Option A |
|---|---|---|
| `pkg/jobs` envelope and `Handler` | Public package (ADR 0016) | Producers and any handler outside this repository |
| `jobs.Handler` / `jobs.HandlerFunc`, `supervisor.WithHandlers` | Public types; the option is internal | Not used. Relevant only to Option B |
| `/api/v1` HTTP API | Served by Community; not declared a public contract | The management service's read and operator surface (§3.1) |
| `config.Config` sections | YAML schema | Not used |

### 2.6 Seams that do not exist and are not proposed yet

- A router-extension option. Needed only for Option B.
- A supervisor lifecycle hook. Needed only for an in-process commercial background component (Option B).
- A pluggable authentication provider beyond `auth.Store`. Needed only for SSO on the Community dashboard.

Each new public interface needs a real consumer first (handoff §3C).

## 3. Public interfaces the selected model requires

### 3.1 HTTP API (Option A)

The management service needs to read health, metrics, capabilities, workers and failed jobs, and to
issue the existing operator actions: failed-job retry and delete, worker restart and capability refresh.
Today `/api/v1` serves the operator API that the embedded dashboard uses (`internal/api/router.go`), and it is
not declared a public contract. Three decisions
come first:

1. **Public contract. Decided (product owner):** declare the read and operator endpoints a public,
   versioned contract, with a stability policy. Nothing is promised until that policy is written.
2. **Machine authentication. Decided (product owner):** a scoped API token per management service. ADR 0009
   authenticates human operators with sessions and CSRF double-submit, and no credential exists for another
   program yet, so the token store and its rotation are new work. Mutual TLS was not chosen. Community keeps
   its local authentication unchanged.
3. **Instance identity.** The manager must tell instances apart. Whether an instance reports a stable
   identifier today is **to verify** against `internal/health` and the capability descriptor (ADR 0014).

### 3.2 `pkg/jobs` (done)

The envelope, `Limits`, `Decode`, protocol v1, `Handler` and `HandlerFunc`. This revision does not change
protocol v1 (§10).

### 3.3 Not proposed

- `pkg/process`, `pkg/redis`, `pkg/supervisor`, or an exported composition API (Option B). Option A does
  not need them.

### 3.4 Versioning

Public packages and the HTTP contract would follow semantic versioning from their first release. Until a
versioning policy is written and approved, nothing is declared public (assessment §7.5).

## 4. Dependency direction

The core depends on nothing commercial. The commercial service depends on the core only through public
contracts: `pkg/jobs` at compile time, and the HTTP contract at run time. The direction is one-way and
enforced by where the code lives.

## 5. Build and distribution

- **Community**: `go build ./cmd/gohorizon`. Its dashboard bundle is committed under `web/dist` (ADR 0008)
  and embedded by `web/embed.go`, so a clean clone builds with no Node.
- **Commercial management service**: built in the private repository. It pins the Community contract
  version it targets, and is deployed separately from Community instances.
- **Guard** (not added). When the first commercial module exists, CI checks that `go list -deps ./...`
  lists no commercial module path, and that this repository does not reference the management
  repository. The step must check its exit status, not the output text. It needs an approved workflow
  change.

## 6. Licensing boundary and commercial model

Status, reconciled 2026-12-04: the Community repository is licensed under **Apache-2.0** (merged in
PR #10). The copyright assignment (C1) is **authorised but not signed**. The trademark policy (C2) is a
**draft**, not adopted. C3 (fork and hosting risk) is accepted. §9 separates these facts.

### 6.1 Model (intended)

| Part | Where | Licence | Notes |
|---|---|---|---|
| Community core (`internal/*`, `cmd/*`, `web/`) | this repository | Apache-2.0 | In effect in the repository. Copyright assignment unsigned (C1) |
| Public contracts (`pkg/*`) | this repository | Apache-2.0 | In effect |
| Documentation | this repository | Not decided | No licence is stated for documentation. Product-owner decision |
| Name and logo | n/a | Trademark policy | Draft (`c2-trademark-policy.draft.md`). Not adopted |
| Commercial management service | private repository | Proprietary EULA, subscription | Intended. Not built. Depends on public contracts only. Any licence key is checked inside the service, never in Community |

Under Apache-2.0 anyone may fork and run the Community code commercially. That is accepted (C3).

### 6.1a What the model protects, and what it does not

Protects:
- The commercial service. It is closed, in a private repository, and depends only on public contracts.
- Commercialisation. Subscriptions, licence keys and the EULA apply to the commercial service. Community
  never checks a licence.
- The name, once the trademark policy is adopted and the mark is filed.

Does not protect:
- The Community code. Anyone may fork it under Apache-2.0, including a cloud provider hosting it (C3).
- A competitor building a management plane on the public contracts. The mitigation is that the contracts
  stay minimal, and the fleet, identity and governance features stay private.

### 6.2 Contributions

- DCO sign-off for future contributions. `CONTRIBUTING.md` asks for it. No CLA.
- DCO does not cover past contributions. History has one human author. The provenance question concerns
  the copyright holder and the author's status, not third parties.

### 6.3 Alternatives considered

| Option | Why not |
|---|---|
| Fair Source / BSL on the core | Conflicts with the Apache-2.0 decision and handoff §6 |
| AGPL-3.0 core with a commercial exception | Deters the target buyers. Not pursued (C3) |
| Apache core plus a commercial dual licence on the core | Needs a CLA over all contributions. Revisit only if a buyer requires it |
| PolyForm Noncommercial (former) | Superseded by the Apache-2.0 decision. Kept in `LICENSE-DECISION.md` |

### 6.4 Core boundary rules

- **Public contracts**: Apache-2.0.
- **MPL-2.0 driver**: `go-sql-driver/mysql` is compiled into the Community binary, unmodified. MPL-2.0 is
  file-level copyleft. Notice text is drafted (`g4-mpl-notice.draft.md`); counsel has not reviewed it.
- **Dual-licensed dependencies** (`nette/schema`, `nette/utils`, `go.yaml.in/yaml/v3`): the product owner
  decided BSD-3-Clause and MIT, as recorded in the audit.
- **Dev-only copyleft** (`lightningcss`, MPL-2.0) is not redistributed.

No licence check is added to the core. The execution path never reads a licence (handoff §3A).

## 7. Phased plan (each phase waits for approval)

| Phase | Work | Changes behaviour or public API? | Needs |
|---|---|---|---|
| 0 | Deliverables A and B (this revision) | No | Review |
| 1 | Licence model; `Limits.MaxAttempts` enforcement | Enforcement changed job semantics | Done: ADR 0016; Apache-2.0 in effect |
| 2 | Dependency guard in CI (§5) | CI only | Approval of a workflow change; a commercial module must exist first |
| 3 | `pkg/jobs` public | Public API | Done: ADR 0016. Versioning policy still to write |
| 4 | Declare the HTTP API v1 read and operator endpoints public (§3.1) | Public contract | Stability policy; machine-auth decision |
| 5 | Language-neutral contract document and conformance tests (§10) | Documentation and tests only | Review of §10 |
| 6 | Node.js producer | New SDK | A concrete Node.js consumer. Not started |
| 7 | Split `internal/supervisor` (1565 lines) | Internal only | Only if a measured need appears |

**Trigger for reconsidering Option B:** a commercial feature that must run inside the execution process.
Until then Option A stands. Revisit through a written proposal, not by changing Community packages.

## 8. Constraints this design preserves

- Community execution is fully functional, with no artificial worker, application or pipeline limits.
- No licence checks in the execution path, in configuration, or in the job envelope.
- Local authentication and the administrator, operator and viewer roles stay in Community.
- No speculative commercial packages and no plugin framework.
- No premature supervisor decomposition.
- No change to the job envelope, protocol v1, Redis key structure, persisted schemas, or existing wire
  behaviour.

## 9. Licensing status, separated

| Question | Current answer | Source |
|---|---|---|
| Licence of the repository | Apache-2.0, in effect | `LICENSE` on `main`; PR #10 |
| Ownership of the existing code | The author holds the copyright until the assignment is signed | C1: authorised, unsigned (`c1-cession-droits-auteur.fr.md`) |
| Company rights | None formally held until C1 is signed. The company is the intended owner | C1 |
| Relicensing of existing code to Apache-2.0 | Authorised by the product owner and done in the repository. Its legal effect on the author's copyright depends on C1 | Product-owner decisions; audit G1 |
| Licence of the commercial service | Not decided in detail. Intended: proprietary EULA and subscription | §6.1 |
| Trademark | Policy is a draft. Clearance search and filing are open | C2: `c2-trademark-policy.draft.md` |
| Dual-licence elections (Nette, go-yaml) | Decided by the product owner: BSD-3-Clause and MIT | Audit §3, §5 |
| Counsel review | Not done for the notices, the C1 draft or the C2 draft | Audit §8 |

## 10. Language-neutral job contract (proposed; extended in revision 2)

This section describes what the code does today, what is undefined, and what needs a decision. It changes
no code, wire format or persisted data. Protocol v1 stays as it is.

### 10.1 What exists

| Element | State | Evidence |
|---|---|---|
| Envelope, protocol v1 | Implemented, public | `pkg/jobs/envelope.go`; `Version = 1` |
| Producer, PHP/Laravel | Implemented | `packages/laravel/src/Jobs/JobPublisher.php`; `tests/integration/jobs_test.go` |
| Consumer and handler, Go | Implemented; one native handler (MySQL sink) | `internal/jobs/runner.go`, `internal/jobs/provider/mysql.go` |
| Producer, Node.js or Go | Not implemented. No SDK (§7 phase 6) | — |
| Wire-contract document | Not written. The Go type and the PHP publisher are the only specification | — |

Envelope fields: `protocol_version`, `job_id`, `application`, `pipeline`, `handler`, `idempotency_key`,
`payload` (raw JSON, at most 1 MiB), `limits` (`timeout_seconds`, `max_attempts`), optional `trace_id`. A
reader refuses any `protocol_version` other than 1.

### 10.2 Delivery semantics (as implemented)

- **At-least-once.** A delivery is acknowledged only after the handler's write returns. A crash before the
  acknowledgement causes redelivery to the same handler.
- **Idempotency is the application's responsibility.** The sink relies on the application's unique key
  (`INSERT … ON DUPLICATE KEY UPDATE`). GoHorizon keeps no ledger of effects (ADR 0015, item 2).
- **Retry is bounded.** After a handler failure the runner checks the delivery count. Once it reaches
  `limits.max_attempts` (0 means no limit), the entry is dead-lettered (ADR 0016).
- **Unroutable entries are acknowledged and counted**, not retried: unknown application, unknown pipeline,
  unregistered handler, or an envelope that does not decode (ADR 0015).
- **Abandoned work is reclaimed** after `DefaultClaimIdle` (5 minutes, `internal/jobs/runner.go`).

### 10.3 Producer authentication and application-level authorisation

Today a producer writes to a Redis stream with the Redis credentials the operator configures for the
service. There is no per-application or per-producer ACL. Namespacing is by key only
(`gohorizon:{application}:{environment}:jobs:{pipeline}`). Any client holding those credentials can publish
to any application's pipeline, and nothing checks that a producer is entitled to the application named in
its envelope.

**Decided (product owner): option C, trusted network, for the first release.** Options A and B stay open for
a later release.

- **A. Redis ACL per application.** Each application gets a Redis user that can write only its own stream
  keys. Enforced by Redis. Needs operator provisioning and a rule for the consumer's own user.
- **B. A producer API.** Producers call an authenticated endpoint that validates the application and
  forwards the envelope. Adds a service on the job path.
- **C. Trusted network.** Adopted for the first release (§10.4).

### 10.4 The explicit trusted-network assumption

If option C is chosen for the first release, the assumption is written down and enforced where it can be:

- Redis is reachable only from the hosts that run producers and the Community service.
- Every producer is trusted to publish only its own application's envelopes.
- The Community service does not treat the `application` field as authenticated.
- The assumption appears in operator documentation before any external producer is supported.

Under this assumption Community is safe only inside one trust domain. A multi-team or multi-customer
deployment needs option A or B first.

### 10.5 Compatibility, additive fields and deprecation

Current rule: `protocol_version` is an integer, and the reader accepts exactly one value. That is safe but
is not a compatibility story. **Decided (product owner):**

- **Additive fields.** A new optional field may be added without a version change. The reader must ignore
  unknown fields. `encoding/json` does this by default, but the behaviour should be tested, not assumed.
- **Breaking changes.** A change to the meaning of a field, an optional field made required, or a change to
  the stream layout needs a new `protocol_version`. That is a Go release first, as `JobPublisher` already
  states. The previous version stays readable for one release, so producers can move.
- **Support window and deprecation.** Not yet decided: the exact period, and whether a v2 reader accepts v1
  entries during a rolling upgrade. Deprecation of a field: one minor release notice, not yet decided.

### 10.6 Duplicate submission and producer retry

- Each `XADD` creates a separate stream entry with its own entry ID. The `job_id` is not checked for
  uniqueness at submission, so two submissions with the same `job_id` are two deliveries.
- A producer that retries after a timeout, without knowing whether the first `XADD` succeeded, causes a
  duplicate delivery. Duplicates are suppressed only if the handler's unique key rejects the second write.
- Recommended contract, not implemented: a producer keeps the same `idempotency_key` and `job_id` on every
  retry of one logical job, and the sink uses `idempotency_key` as its unique key.
- **Decided (product owner):** no deduplication at submission. Producers reuse the same `idempotency_key` on
  retry, and the application's unique key rejects the duplicate. A Redis `SET NX` gate was not chosen, since
  it adds a key and a write path.

### 10.7 Dead-letter transfer: idempotency and crash recovery

- **Atomicity (as implemented).** Dead-lettering is one Redis script, `deadLetterScript` in
  `internal/redis/jobs.go`, called by `DeadLetterJob`. In one step it checks the entry is still pending and
  has reached `max_attempts`, copies it with its payload to the dead-letter stream, increments the durable
  count, and acknowledges the original. A crash cannot leave the work both pending and copied, or copied and
  uncounted.
- **Failure of the script.** If the script fails it acknowledges nothing, so the entry stays pending and the
  transfer is attempted again on redelivery.
- **Lost reply.** If the script succeeds but its reply is lost, the retry finds the entry no longer pending and
  the script returns 0, so nothing is copied twice. **To verify:** a named test for this case. The existing
  `DeadLetter` tests in `internal/redis/jobs_test.go` and `internal/jobs/runner_test.go` do not yet name it.
- **Operator actions on native dead letters** (list, retry, delete) are not verified in this revision. The
  Laravel failed-jobs path is separate.
- Changing this behaviour would change persisted data and is out of scope.

### 10.8 Results

Job results are deliberately outside the initial producer contract. A producer learns an outcome only from
the effect in the application's own database, or from the history the operator sees. There is no result
stream, callback or polling endpoint.

Reasons: results would add a second persisted stream and a second contract for every language, and the
application's own tables already hold the effect. Revisit only when a concrete producer needs a result it
cannot read from its own data. **Decided (product owner):** not in the initial contract.

### 10.9 Roadmap for the contract

| Step | Work | Changes wire or data? | Needs |
|---|---|---|---|
| A | Write `docs/architecture/job-wire-contract.md`: v1 as implemented, the semantics in §10.2 and §10.6–10.7, the gaps marked | No | Review |
| B | Decide producer authentication (§10.3) and the compatibility policy (§10.5) | No (decision only) | Product owner |
| C | Conformance tests any producer can run against a running service, with the PHP publisher as the first client. Include the repeated dead-letter case (§10.7) | No (tests only) | Approval of location |
| D | Node.js producer | New SDK | A concrete consumer. Not started |

## 11. Unresolved decisions

Product owner. Decided items are kept for the record:

1. Option A (separate management service) as the commercial model. **Decided.** The trigger for Option B
   is still to be set (§2.1, §2.2).
2. Machine authentication for the HTTP API: scoped API token (§3.1, item 2). **Decided.**
3. HTTP API v1 read and operator endpoints as a public contract (§3.1, item 1). **Decided.**
4. Producer authentication for the first release: trusted network (§10.3, §10.4). **Decided.**
5. Compatibility: additive fields without a version change, breaks need a new version (§10.5). **Decided.**
   Support window and deprecation period still open.
6. Submission deduplication: none; the sink dedupes (§10.6). **Decided.**
7. Job results: not in the initial contract (§10.8). **Decided.**
8. Trademark policy: adoption, clearance and filing (C2). **Open.**

Still open for the product owner: the support window and deprecation period (item 5), the trigger for
reconsidering Option B (item 1), and the trademark policy (item 8).

Legal (counsel):

1. The copyright assignment (C1), including whether any co-owner must consent.
2. The MPL-2.0 notice text and placement (G4).
3. The trademark policy review (C2).
4. Whether the commercial EULA and subscription terms fit the intended model (§6.1).

Engineering verification (no decision needed; do before the relevant phase):

1. Whether an instance reports a stable identifier (§3.1, item 3).
2. A test for the repeated dead-letter transfer after a lost reply (§10.7).
3. Operator actions for native dead letters (§10.7).
