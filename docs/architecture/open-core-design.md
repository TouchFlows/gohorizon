# Open-core design (Deliverable B, revision 3)

**Status: design only. Nothing here is implemented, and no structural code change is authorised.**
Each phase in §7 waits for product-owner review and explicit approval. The selected integration model
(§2.2) is the approved architectural direction, confirmed by the product owner. Everything else
marked *proposed* is future work.

The design depends on [open-core-assessment.md](open-core-assessment.md) and on ADRs 0004, 0009, 0010,
0011, 0014, 0015 and 0016. Its structure follows the handoff §3 principles: a clean core, explicit
boundaries, no speculative abstraction, no edition checks in the execution path.

## 0. What changed in revision 3

Final review corrections, with no change to the approved direction (Option A) and no implementation authorised:

- §3.1 specifies the machine-token contract: instance scope, separate read and operator permissions, runtime
  revocation and rotation, ownership, audit and the responsible human. Implementation is a later phase.
- §2.4 states the Redis boundary: Enterprise uses only the HTTP API, and producers use the producer contract.
- §3.2 and §2.5 separate the decision to make `pkg/jobs` public from its publication as a versioned contract.
- §10.2 states how permanent rejections (discards) and transient producer failures become visible to operators,
  and records the mixed-version risk.
- §10.5 separates the compatibility guarantee, the deprecation notice period and mixed-version operation.
- §10.6 and §11 correct idempotency: there is no submission-level deduplication. Handlers own their idempotency.

## 0a. What changed in revision 2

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

**Redis boundary.** The management service never connects to Redis and never reads or writes a stream, a
key, or a dead-letter record. It reads and acts on Community only through the documented HTTP API (§3.1).
Producers are the only other writers to the job streams, and they use the producer contract in §10. Enterprise
needs no Redis credentials, and no design in this document requires them.

### 2.5 Seams that exist now

| Seam | Type | Use under Option A |
|---|---|---|
| `pkg/jobs` envelope and `Handler` | Supported contract, published under docs/adr/0019 (§3.2) | Producers and any handler outside this repository |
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

1. **Public contract. Decision made (product owner); publication not done.** The product owner has decided that
   the read and operator endpoints are to become a public contract. That is a decision. Publication is the
   separate step that makes them a documented, versioned and supported contract, with a stability policy. It
   needs that policy written first, and nothing is promised until it is published.
2. **Machine authentication. Decided (product owner):** a scoped API token per management service. ADR 0009
   authenticates human operators with sessions and CSRF double-submit, and no credential exists for another
   program yet, so the token store and its rotation are new work. Mutual TLS was not chosen. Community keeps
   its local authentication unchanged.
3. **Instance identity.** The manager must tell instances apart. Before this change an instance reported no
   stable identifier: the health report and the capability descriptor carried only configured names, a start
   instant that changes on every restart, and a count shared by every instance of an application. Each instance
   now keeps a random version-4 UUID beside its storage database and publishes it as `instance_id` in the health
   report (PR #44). The capability descriptor (ADR 0014) is the application's own answer, so it does not carry it.

**Machine token contract (implemented, docs/adr/0018).** The security properties below are the required
contract. Everything here is implemented, including the delegated user assertion (docs/adr/0020). This section
does not design a full identity system.

- **Scope.** A token is bound to one Community instance. Community refuses a token presented to any other
  instance.
- **Permissions.** Read and operator-action permissions are separate. A read-only token cannot retry,
  delete or restart. Operator actions (failed-job retry and delete, worker restart, capability refresh)
  require the operator permission, which a read permission never implies.
- **Lifecycle.** A token can be created, rotated and revoked while Community runs, with no restart. A revoked
  token is refused on its next request. Rotation overlaps the old and new token for an overlap window. **Decided
  (industry standard):** the default is 24 hours. An operator may shorten it, including to zero for immediate
  revocation, but not lengthen it beyond 7 days without a separate decision. Token secrets are stored hashed and are shown once, at creation.
- **Ownership.** Each token records the human who created it, the creation time, the instance it is bound to
  and the permissions it holds.
- **Audit.** Every request authenticated by a machine token is audited with the token identity, the action,
  the target and the outcome, under the audit rules in ADR 0010.
- **Responsibility.** An operator action that Enterprise initiates for a human user records both the token and
  that human. An action with no responsible human is refused, not recorded as anonymous.
  **Implemented, approved by the product owner (§11 item 9; docs/adr/0020). Industry pattern: OAuth 2.0 Token Exchange, RFC 8693, on-behalf-of:**
  Enterprise sends its machine token together with a short-lived assertion of the user's identity, signed by
  Enterprise's key and bound to one Community instance, valid for at most five minutes. Community verifies the
  signature against a key registered at token creation, and refuses an assertion for any other instance or past
  its expiry. The user's role on the instance (administrator, operator or viewer, ADR 0010) also limits the
  action, so a delegated request is never more powerful than the user would be locally. Community records the
  token, the asserted user and the action.
- **Out of scope.** A full identity system, single sign-on for machines, and any token-issuing user interface.
  Each is specified separately if needed.

### 3.2 `pkg/jobs` (status)

`pkg/jobs` is in the repository (`pkg/jobs/envelope.go`, `pkg/jobs/handler.go`). It holds the envelope, `Limits`,
`Decode`, protocol v1, `Handler` and `HandlerFunc`. ADR 0016 decision 5 makes it the public job contract.

Two things are separate:

- **Decision.** The product owner has decided that `pkg/jobs` is the public contract. That is recorded.
- **Publication.** A documented, versioned and supported contract. Done under docs/adr/0019, which is accepted:
  `pkg/jobs` is declared supported in docs/architecture/job-wire-contract.md, and the HTTP API in docs/api.md.
  Publishing a version as a tag or release is still a maintainer decision (docs/adr/0019, decision 8).

This revision does not change protocol v1 (§10).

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
| 3 | `pkg/jobs` public | Public API | Done: ADR 0016. Versioning policy ADR 0019 accepted; published |
| 4 | Declare the HTTP API v1 read and operator endpoints public (§3.1) | Public contract | Stability policy; machine-auth decision |
| 5 | Language-neutral contract document and conformance tests (§10) | Documentation and tests only | Review of §10 |
| 6 | Node.js producer | New SDK | Built in `sdk/node` with a conformance test (§10.9 step D). Not published |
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

## 10. Language-neutral job contract (extended in revisions 2 and 3; status refreshed)

This section describes what the code does today, what is undefined, and what needs a decision. It changes
no code, wire format or persisted data. Protocol v1 stays as it is.

### 10.1 What exists

| Element | State | Evidence |
|---|---|---|
| Envelope, protocol v1 | Implemented, public | `pkg/jobs/envelope.go`; `Version = 1` |
| Producer, PHP/Laravel | Implemented | `packages/laravel/src/Jobs/JobPublisher.php`; `tests/integration/jobs_test.go` |
| Consumer and handler, Go | Implemented; one native handler (MySQL sink) | `internal/jobs/runner.go`, `internal/jobs/provider/mysql.go` |
| Producer, Node.js | Implemented: `sdk/node`, a private package. Conformance in `tests/integration/conformance_node_test.go` | `sdk/node/src/publisher.js` |
| Producer, Go | Not implemented | — |
| Wire-contract document | Written: `docs/architecture/job-wire-contract.md`, supported under ADR 0019. The Go type remains the reference for the envelope | `job-wire-contract.md` |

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
- **Permanent rejection is acknowledged, counted and not retried.** The runner discards an entry that no
  redelivery can fix (ADR 0015): a payload that does not decode or fails its handler's schema (§10.10), an envelope for another pipeline,
  an unregistered handler, or a protocol version this reader does not read. It is acknowledged, so it leaves
  the stream. Nothing is dead-lettered and nothing retries it.
- **Operators see discards** in four places, all existing: `jobs[].discarded` in `GET /api/v1/health`
  (lifetime total, persisted); `gohorizon_jobs_discarded_total{pipeline}` in `/metrics`; the
  `GoHorizonJobsDiscarding` warning alert, which fires on any increase in fifteen minutes; and the service
  log line that names the entry and the reason. The runbook (`docs/runbook.md`) explains the counts.
- **Transient producer failure is not visible to GoHorizon.** A submission that fails before `XADD` reaches
  Redis, or times out with an unknown outcome, never creates a stream entry, so the runner cannot count it. The
  producer is the only party that sees it. Producer-side metrics are not part of the current contract.
- **Mixed-version risk.** A v2 entry read by a v1 reader is a permanent rejection, so it is discarded and counted,
  not held. A v2 producer must not start until every reader that consumes its stream can read v2 (§10.5).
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

Option C is the decided first-release model, so the assumption is written down and enforced where it can be:

- Redis is reachable only from the hosts that run producers and the Community service.
- Every producer is trusted to publish only its own application's envelopes.
- The Community service does not treat the `application` field as authenticated.
- The assumption appears in operator documentation before any external producer is supported.

Under this assumption Community is safe only inside one trust domain. A multi-team or multi-customer
deployment needs option A or B first.

### 10.5 Compatibility, additive fields and deprecation

Current rule: `protocol_version` is an integer, and the reader accepts exactly one value (1). That is safe, but on
its own it is not a compatibility story. The points below are kept separate.

- **Additive optional fields (decided).** A new optional field may be added without a version change. The
  reader must ignore unknown fields. `encoding/json` does this by default, but the behaviour should be tested,
  not assumed.
- **Breaking changes (decided).** A change to the meaning of a field, an optional field made required, or a
  change to the stream layout needs a new `protocol_version`. It ships as a Go release first, as `JobPublisher`
  already states.
- **Compatibility guarantee for previous versions (decided, industry standard).** A previous protocol version
  stays readable for 12 months after the new one ships. The product owner decided this window (§11 item 5).
- **Deprecation notice period (decided, industry standard).** A field or version is marked deprecated in the
  documentation and release notes at least 6 months before removal. Removal is never in a patch release.
- **Mixed-version operation during rolling upgrades (decided).** A v2 reader accepts v1 entries for the whole
  support window. A producer emits a new version only after every consumer of its stream reads that version. An
  older reader discards a newer entry (§10.2), so this order is required.

### 10.6 Duplicate submission and producer retry

- **No submission-level deduplication (decided).** Each `XADD` creates a separate stream entry with its own
  entry ID. GoHorizon does not check `job_id` or `idempotency_key` for uniqueness at submission, so two
  submissions with the same keys are two deliveries. A Redis `SET NX` gate was considered and not chosen, since
  it adds a key and a write path.
- **Producer contract (decided).** A producer reuses the same `job_id` and `idempotency_key` for every retry of
  one logical submission. A producer that retries after a timeout, without knowing whether the first `XADD`
  succeeded, may cause a second delivery. That is expected, and the contract requires the same keys so the
  handler can recognise the duplicate.
- **Handler responsibility.** The application handler is responsible for making its effects idempotent. The
  current MySQL sink is one implementation of that responsibility: it writes with `INSERT … ON DUPLICATE KEY
  UPDATE` on the application's unique key (ADR 0015, item 2). It is not a guarantee that every handler or sink
  deduplicates. A handler that is not idempotent applies a duplicate delivery a second time.

### 10.7 Dead-letter transfer: idempotency and crash recovery

- **Atomicity (as implemented).** Dead-lettering is one Redis script, `deadLetterScript` in
  `internal/redis/jobs.go`, called by `DeadLetterJob`. In one step it checks the entry is still pending and
  has reached `max_attempts`, copies it with its payload to the dead-letter stream, increments the durable
  count, and acknowledges the original. A crash cannot leave the work both pending and copied, or copied and
  uncounted.
- **Failure of the script.** If the script fails it acknowledges nothing, so the entry stays pending and the
  transfer is attempted again on redelivery.
- **Lost reply.** If the script succeeds but its reply is lost, the retry finds the entry no longer pending and
  the script returns 0, so nothing is copied twice. Covered by `TestDeadLetterRetryAfterALostReplyCopiesNothingTwice`
  in `internal/redis/jobs_test.go`, which runs against a live Redis and fails if the retry copies or counts again.
- **Operator actions on native dead letters.** Requeue and purge through the API are implemented (PR #41,
  under ADR 0017, now accepted). The dashboard's Dead letters screen offers both. The Laravel failed-jobs
  path is separate.
- Changing this behaviour would change persisted data and is out of scope.

### 10.8 Results

Job results are deliberately outside the initial producer contract. A producer learns an outcome only from
the effect in the application's own database, or from the history the operator sees. There is no result
stream, callback or polling endpoint.

Reasons: results would add a second persisted stream and a second contract for every language, and the
application's own tables already hold the effect. Revisit only when a concrete producer needs a result it
cannot read from its own data. **Decided (product owner):** not in the initial contract.

**Revisited (product owner, 2026-12-16):** a result stream is approved for producers that trigger further work on
completion, the Talkwalker task routing in `docs/architecture/php-task-routing.md`. Results are appended in the same step as
the acknowledgement or dead-letter, so each completed entry has exactly one result. **Built:** the contract section is
`docs/architecture/job-wire-contract.md` §12; the runner and router wiring is in `internal/jobs` and `internal/redis`, with
tests in `internal/redis`, `internal/jobs` and the conformance suite. Retention: the service never trims the results
stream; the initiator removes entries after reading them (`XACK` and `XDEL`).

### 10.9 Roadmap for the contract

| Step | Work | Changes wire or data? | Needs |
|---|---|---|---|
| A | Write `docs/architecture/job-wire-contract.md`: v1 as implemented, the semantics in §10.2 and §10.6–10.7, the gaps marked | No | Done: on main (ADR 0019) |
| B | Decide producer authentication (§10.3) and the compatibility policy (§10.5) | No (decision only) | Done: §11 items 4 and 5 |
| C | Conformance tests any producer can run against a running service, with the PHP publisher as the first client. Include the repeated dead-letter case (§10.7) | No (tests only) | Done: `tests/integration/conformance_test.go` (Go runner, raw envelopes) and `tests/integration/conformance_php_test.go` (PHP publisher as the first client: valid, key bound, attempts). The lost-reply case is in `internal/redis` |
| D | Node.js producer | New SDK | Done: `sdk/node` (private, not published), with `tests/integration/conformance_node_test.go` running it against the Go runner. The bots gateway (plan P5) is the concrete consumer |

### 10.10 Handler payload schemas (decided; D1 to D5 merged)

**Problem.** The envelope is standardised, but its `payload` is not. The runner treats it as opaque (`pkg/jobs/envelope.go`).
The MySQL sink requires `source`, `record_id` and `data`, and checks them when it runs (§7). The PHP publisher checks the
same fields before it publishes. A failed check at run time is a handler failure, so it is retried, not rejected. A producer in any
other language has no shared rule to follow, and a payload the handler cannot decode is retried without bound at
`max_attempts` 0 (`job-wire-contract.md`, gaps 2 and 3).

**Proposal.**

- **One schema per handler.** Each handler's payload is described by a JSON Schema, draft 2020-12, one file per handler and
  version. The schema is the shared contract. A producer in any language validates against it, and the handler's own decoder
  is tested against the same fixtures.
- **Location (decided).** `pkg/jobs/schemas/<handler>/v1.json`, inside the existing `pkg/jobs` package, so no new top-level
  folder is created. Built as `pkg/jobs/schemas/provider.fetch-and-store/v1.json`, with fixtures beside it.
- **Producer validation.** A producer validates before it publishes, so a mistake fails at the call site, not in the stream.
- **Runner validation.** The runner validates the payload against the handler's schema before it calls the handler. A payload
  that fails is a **permanent rejection**, with the same treatment as a bad envelope (§4 of the wire contract): it is
  acknowledged, counted under `discarded`, and not retried. This closes gap 2. It is a behaviour change and needs approval.
- **Versioning.** The envelope's `protocol_version` does not change. The payload schema follows the same compatibility rules
  as the envelope (§10.5): an additive optional field needs no version change, and a breaking change needs a new schema
  version, served alongside the old one for the support window. The handler name is not changed for an additive change.
- **Conformance.** Valid and invalid example payloads live beside the schema. Each producer's test suite, and the runner's
  tests, must accept and refuse the same examples. This is the language-neutral check.

**What this does not do.** A schema does not replace idempotency. A valid payload can still be delivered twice, and the
handler still needs its unique key (§5 of the wire contract). A schema also does not check the handler's business rules
beyond its shape.

**Costs and approvals needed.**

- A JSON Schema validator in the Go runner, and in each producer language. Adding dependencies needs approval (CLAUDE.md
  rule: no new dependencies without asking).
- Validating up to 1 MiB of JSON on every delivery costs CPU. It should be measured before it is enabled on the runner.
- The change to runner behaviour for bad payloads (retry becomes discard) needs approval.

**Phases, each waiting for approval.**

| Step | Work | Changes behaviour? | Needs |
|---|---|---|---|
| D1 | Approve this decision: format, location, enforcement, versioning. **Approved by the product owner.** | No | Done |
| D2 | Write the schema and fixtures for `provider.fetch-and-store`, version 1 | No | Merged (§11 item 11) |
| D3 | The PHP publisher validates against the schema, replacing its hand-written checks | Publisher only | Merged (§11 item 11) |
| D4 | The runner validates and discards a bad payload as a permanent rejection | Yes: retry becomes discard | Merged (§11 item 11) |
| D5 | Conformance tests shared by the producer and runner suites | Tests only | Merged (§11 item 11) |

## 11. Unresolved decisions

Product owner. Decided items are kept for the record:

1. Option A (separate management service) as the commercial model. **Decided.** The trigger for Option B
   is still to be set (§2.1, §2.2).
2. Machine authentication for the HTTP API: scoped API token (§3.1, item 2). **Decided.**
3. HTTP API v1 read and operator endpoints: decided to be public (§3.1, item 1). Publication as a versioned,
   supported contract is item 10. **Decided (the decision only).**
4. Producer authentication for the first release: trusted network (§10.3, §10.4). **Decided.**
5. Compatibility: additive optional fields without a version change; breaking changes need a new version
   (§10.5). **Decided.** Support for previous versions: 12 months. Deprecation
   notice: 6 months. Mixed-version rule: consumers first, then producers (§10.5). Confirmed by the product owner
   in docs/adr/0019, accepted.
6. Idempotency: no submission-level deduplication. Producers reuse `job_id` and `idempotency_key` on retry;
   each handler makes its own effects idempotent (§10.6). **Decided.**
7. Job results: not in the initial contract (§10.8). **Decided.**
8. Trademark policy: adoption, clearance and filing (C2). **Open.**
9. Machine-token details: rotation overlap is decided (24 hours by default, §3.1). **Decided.** Operator actions
   may be delegated: the human user is asserted to Community by a signed, short-lived assertion, and that user's
   own role limits the action (§3.1, docs/adr/0020). **Decided and implemented.**
10. Publication of `pkg/jobs` and the HTTP API as versioned, supported contracts. **Decided and published:** the
    versioning policy is accepted (docs/adr/0019), and both contracts are declared supported (docs/api.md and
    docs/architecture/job-wire-contract.md). Publishing a version as a tag or release is a separate maintainer decision.
11. Handler payload schemas: JSON Schema per handler, validated by producers and by the runner, with the location
    `pkg/jobs/schemas/` and a permanent discard for a bad payload (§10.10). **Decided and built:** steps D1 to D5
    are merged. The Go runner validates with `github.com/santhosh-tekuri/jsonschema/v6`, the PHP publisher with
    `opis/json-schema` 2.6.3, and a bad payload is discarded rather than retried.

Still open for the product owner: item 8 above, and the trigger for reconsidering Option B (item 1).

Legal (counsel):

1. The copyright assignment (C1), including whether any co-owner must consent.
2. The MPL-2.0 notice text and placement (G4).
3. The trademark policy review (C2).
4. Whether the commercial EULA and subscription terms fit the intended model (§6.1).

Engineering verification (no decision needed; do before the relevant phase):

1. Whether an instance reports a stable identifier (§3.1, item 3). **Verified:** it did not; now `instance_id` in the health report (PR #44).
2. The lost-reply dead-letter case (§10.7) is covered by `TestDeadLetterRetryAfterALostReplyCopiesNothingTwice` (PR #18).
3. Operator actions for native dead letters (§10.7). **Verified and built:** requeue and purge through the API (PR #41; a changed entry answers 409, PR #46, ADR 0017), and the dashboard's Dead letters screen (PR #47).
