# Phase 0 — repository audit and implementation proposal

## The request this answers

> quote message in doc
> commit+push, report ACT CI
> start at plan 0 in attached doc

"Plan 0" is §13's **Phase 0 — repository audit and design validation** in
`docs/architecture/GOHORIZON-EXTENDED-AGENT-HANDOFF.md` (identical to the attached file, checked by
checksum). §17 scopes it: *perform Phase 0 only, do not implement the migration*.

## What was inspected, and how

- Repository `f543b9f` on `main`, working tree clean apart from the uncommitted CI hint change that
  travels with this document.
- Read: `README.md`, `PLAN.md`, `docs/implementation-status.md`, `docs/ROADMAP.md`, the ADR index
  (`docs/adr/0001`–`0014`; 0003, 0004 and 0009–0014 read in full), `go.mod`, `internal/**`,
  `packages/laravel/**` (source and test layout), `tests/**`, `.github/workflows/*.yml`,
  `deployments/prometheus/*`, `web/src`.
- Ran: `go build ./...` → exit 0; `go test -race ./...` → exit 0, 12 packages reported `ok`. The acceptance
  suite (`tests/integration`, `tests/browser`) is skipped without `GOHORIZON_E2E=1`; it ran in CI on
  this commit's parent (`act push` green locally, GitHub CI `47109849326` success).
- Not run here: the Laravel package's own PHPUnit suite, the MariaDB/NestJS workloads (neither exists
  in this repository), any benchmark.

## 1. Current architecture map

| Area | Path | What it actually does |
|---|---|---|
| Entry point / CLI | `cmd/gohorizon/main.go` | `run`, `validate`, `passwd` subcommands; builds the supervisor from config |
| Configuration | `internal/config/config.go`, `validate.go` | YAML + `${VAR}` expansion, pure validation; `applications[].supervisors[]` with `workers.min/max`, queues, timeouts |
| Redis ownership | `internal/redis/keys.go`, `client.go` | Every key is `gohorizon:{app}:{env}:…`: `events` stream, `coord:lock:supervisor`, `…:loss`, `coord:supervisor:{id}`. No job stream, no scan, no raw client escape |
| Telemetry ingestion | `internal/telemetry/consumer.go`, `event.go`; `internal/redis/stream.go` | `XReadGroup`/`XAck` on `…:events`, dedupe by event id, sink to SQLite; counters published on health |
| Worker processes | `internal/process/manager.go`, `spec.go`, `state.go`, `record.go`, `probe*.go` | Slots, crash backoff, adoption by kernel start time + `--name`, SIGTERM then SIGKILL escalation. `LaunchSpec.Args()` renders `php artisan queue:work` argv — PHP-specific by construction |
| Supervisor orchestration | `internal/supervisor/service.go` | Lock acquire/renew/fence, loss record, probe loop, queue sampling, pruning, `Run` joins the loss write |
| Application adapter | `internal/adapter/capabilities.go`, `queues.go`, `failed*.go` | Runs `php artisan gohorizon:capabilities|inspect|failed:list --json`, validates payload schemas |
| History | `internal/metrics/store.go` | SQLite (`modernc.org/sqlite`) tables `recorded_events`, `jobs`, `queue_buckets`, `queue_hourly_buckets`, `queue_daily_buckets` |
| HTTP API | `internal/api/router.go` | `/metrics`, `/api/v1/session`, `/health`, `/capabilities`, `/metrics`, `/jobs`, `/jobs/{id}`, `/failed`, `POST /workers/{worker}/restart`, `POST /failed/{job}/retry`, `DELETE /failed/{job}` |
| Dashboard | `web/src`, embedded `web/dist` | Overview, queues, workers, jobs, failed jobs, metrics; actions gated on the capability descriptor |
| Laravel package | `packages/laravel/src` | `Telemetry/` (lifecycle events via `RedisStreamPublisher`), `Console/` (capabilities, inspect, failed:list), `Inspection/`, `Redis/Keys.php`. No job publishing |
| Tests | `tests/integration` (real service + Laravel + Redis), `tests/browser` (Playwright), `tests/rehearsal` (tagged Prometheus/Alertmanager fixture) | Acceptance and rehearsal are behind `GOHORIZON_E2E=1` / build tag respectively |

## 2. Capability matrix

Statuses: **implemented** (code exists), **tested** (covered by a test named here), **documented**
(README/ADR/runbook), **planned** (stated direction only), **absent** (no code).

| Capability | Status | Evidence |
|---|---|---|
| Managed PHP/Laravel worker supervision | implemented, tested, documented | `internal/process`, `internal/supervisor`, `tests/integration/e2e_test.go`, README |
| Single-supervisor lock, renewal, fencing | implemented, tested, documented | `internal/redis/lock.go`, `service.go` `renewLoop`/`fence`, ADR 0004 |
| Durable lock-loss record and rehearsals | implemented, tested, documented | `internal/redis/loss.go`, `tests/rehearsal/*`, ADR 0014, `docs/runbook.md` |
| Telemetry stream, dedupe, retry | implemented, tested | `internal/telemetry/consumer.go`, `consumer_test.go` |
| Historical metrics and rollups | implemented, tested | `internal/metrics/store.go` |
| Queue depth, failed jobs, capability descriptor | implemented, tested | `internal/adapter`, `internal/api` |
| Health, Prometheus export, rules | implemented, tested | `internal/api/prometheus.go`, `deployments/prometheus/*`, `prometheus_rules_test.go` |
| Auth, roles, CSRF, audit lines | implemented, tested | `internal/auth`, ADR 0009–0012 |
| Dashboard | implemented, tested | `web/`, `tests/browser` |
| **Runtime abstraction (`Runtime` interface)** | **absent** | `process.Spec` carries a `LaunchSpec` that renders PHP argv; there is no interface a second runtime could implement |
| **Native Go job runtime (goroutine pool, handler registry)** | **absent** | nothing outside `process` starts or tracks execution |
| **Language-neutral job envelope / protocol version** | **absent** | no `protocol_version`, no handler identity, no idempotency key in any code path |
| **Go-native job transport (job stream, claim, ack after commit)** | **absent** | `internal/redis/keys.go` declares only `events` and `coord:*`; `stream.go` has `XReadGroup`/`XAck` but no `XAUTOCLAIM`, so even telemetry has no cross-process recovery of abandoned pending entries |
| **Pipeline stages, bounded queues, backpressure** | **absent** | no fetch/process/persist code, no stage metrics |
| **Provider rate/concurrency policy, circuit breaking** | **absent** | — |
| **MariaDB adapter, batching, idempotent upserts** | **absent** | only `modernc.org/sqlite` in `go.mod`; no MySQL driver, no `database/sql` use outside SQLite |
| **Node.js/TypeScript producer SDK** | **absent** | not in this repository |
| **Edition/licence gating** | **absent, and must stay so** | no licence checks; `LICENSE` is PolyForm Noncommercial, recorded in `LICENSE-DECISION.md` |

## 3. Gap analysis

The gaps are not gaps in the control plane; they are all in the **execution plane**, which currently
means "PHP processes GoHorizon launches". Concretely:

1. **No seam for a second runtime.** `process.Manager` is bound to `LaunchSpec.Args()` → `queue:work`
   argv, `WorkerName` regex, and adoption by argv. A Go runner shares none of those. The useful
   abstraction is lifecycle/health only (start, stop, health, capability), not execution: the PHP
   manager keeps its argv and adoption logic in its own adapter.
2. **No job protocol.** `internal/telemetry` consumes Laravel's *event* payloads, which are
   deliberately not a job contract (`internal/telemetry/event.go` validates telemetry identity). The
   neutral envelope in §4 of the handoff has no counterpart in code.
3. **No job transport.** `internal/redis/keys.go` documents the namespace as complete for telemetry
   and coordination; adding jobs means extending `Keys` with a `jobs` segment (and its test
   `keys_test.go`, which currently asserts the full key set).
4. **No claim/recovery for abandoned work.** `Stream` in `internal/telemetry/consumer.go` exposes
   only read and ack. At-least-once with crash recovery needs `XAUTOCLAIM` (or `XCLAIM` plus a
   pending scan), which no code exercises today.
5. **No durable idempotency ledger.** SQLite holds *metrics*, not job outcomes; `recorded_events`
   dedupes telemetry, not effects.
6. **No application database access.** GoHorizon never connects to the application's MariaDB; per
   §7 that is a deliberate separation today, and crossing it is a product decision, not an
   implementation detail.

## 4. Risks and compatibility constraints

- **Key ownership is load-bearing.** `internal/redis/keys.go` forbids building keys outside the
  namespace, and safety rule 1 in the README ("Go never reads or writes a Laravel queue key") is
  enforced by tests. A job transport must be a new segment under `gohorizon:`, never `queues:*`.
- **Adoption safety.** A second runtime must not reuse `process`'s adoption path: pids alone are
  never trusted, and argv `--name` is PHP-specific.
- **Single deployment, single supervisor.** The lock assumes one pool; a native runtime started by
  the same service inherits that assumption and must stop at the fence like the PHP managers do.
- **Durability of a job stream is different from telemetry.** Losing a telemetry event loses history;
  losing a job loses work. The deployment's Redis persistence (`docs/runbook.md`) is written for the
  former; a job stream needs an explicit policy decision.
- **Dependency discipline.** MariaDB needs a driver (`go-sql-driver/mysql`) and a bounded pool; per
  the working agreement and handoff §16.8 that is an approval question, not a silent `go get`.
- **License boundary.** No edition gating may be added before the product decision (§15.7); nothing
  in this plan touches it.
- **CI cost.** Acceptance and browser suites take ~8 minutes and already gate pushes; native-runtime
  tests should be unit-level with a real Redis only where the transport is the subject.

## 5. Decisions that unblock Phase 1

Decided 3 December 2026, on `f33234a`, and recorded as
[ADR 0015](../adr/0015-job-execution-plane.md). Each answer says what was chosen, what was
rejected and why; the log has the question, this section has the answer.

**1. GoHorizon may hold MariaDB credentials — scoped to one schema, one user.** The native
runtime writes through `applications[].database` (`dsn_env`, so the password is never in the YAML),
with a dedicated user that has no DDL rights: the application's migrations still own the schema,
and a pipeline names the tables its handlers may write. Rejected: routing every write through an
application HTTP endpoint. It adds a hop and a second failure domain to every batch, and the
endpoint would still write the row, so the ledger question is unchanged; its credential is also an
application credential. Consequence: GoHorizon becomes an execution-plane participant, which is
what §3 describes, and the credential's blast radius is one schema rather than the server.

**2. The idempotency ledger is the application's own unique key, in the application database.**
The handler's write is the ledger — `INSERT … ON DUPLICATE KEY UPDATE` (or `DO NOTHING`) against a
unique source key, in the same transaction as the batch. GoHorizon keeps no second ledger: the
`job_results` table this audit first proposed is dropped. Rejected: a ledger in GoHorizon's SQLite,
because it cannot commit with the business write, and a crash after the application commit but
before the ledger write would be acknowledged into a duplicate on redelivery — the very window
§5 names. Only the application's transaction can make the effect and its key atomic. Consequence:
the delivery state GoHorizon keeps is the stream's own (attempts, claim, ack), never a record of
which effects happened.

**3. The native runtime runs inside the service, as a bounded pool.** No second process and no
second lock holder: the fence already stops the managers, and a runner that owned the lock
separately would reintroduce the two-owners state the lock exists to prevent. Rejected: a separate
`gohorizon jobs run` daemon with its own ownership. §3.1's requirement is that the control-plane
**API** stays out of the per-job path, which a goroutine pool satisfies — no HTTP call per job.
Consequence: one new config surface, `applications[].pipelines[]` (name, stream, concurrency,
handlers), started and stopped with the managers; `gohorizon jobs` does not exist yet.

**4. A job stream requires Redis persistence.** The jobs runtime refuses to start unless
`INFO persistence` reports `aof_enabled:1` and `INFO memory`'s `maxmemory_policy` is not
`allkeys-*` or `volatile-*`, with the reason in the startup error. Rejected: RDB-only or "best
effort", because a Redis restart then loses work that cannot be recreated, unlike telemetry events.
Consequence: the runbook's Redis section needs this requirement when the runtime ships.

**5. The job publisher joins `gohorizon/laravel`.** One package, one version, two capabilities:
the existing telemetry API is untouched and `Jobs/JobPublisher.php` is additive. Rejected: a second
Composer package, because two packages over one envelope would drift and every consumer would
have to track both versions.

**6. The native runtime is in scope for Phase 1 — additively.** PHP supervision, its tests and its
CI job are untouched, and the runtime is off until a pipeline is configured. Rejected: deferring it
behind the adapter era, because the transport, envelope and claim/ack ordering are what later phases
build on, and each is proved without touching the PHP path. The licence boundary (§15.7) is **not**
a Phase 1 input: no edition gating is added.

## 6. What Phase 1 starts with

Two increments; the first needs no new dependency, so it can start now.

**1a — contract, transport and runner.** Laravel publishes one versioned envelope with `XADD` to a
new `…:jobs:{pipeline}` stream; the service claims it from a consumer group, hands it to a
registered handler, and acknowledges only after the sink returns. The sink is an interface, and the
test's fixture sink stands in for MariaDB.

- `internal/jobs/envelope.go` — protocol v1, `Validate()` (required fields, payload cap, idempotency
  key shape), `Version`; `envelope_test.go` (round-trip, missing field, unknown version, oversize).
- `internal/redis/keys.go` — `Jobs(pipeline)`, `JobsGroup(pipeline)`; `keys_test.go` extended (it
  asserts the full key set today).
- `internal/redis/jobs.go` — ensure-group, read-new, `XAutoClaim` pending, ack, behind the small
  interface the runner takes.
- `internal/jobs/runner.go` — bounded pool, handler registry, ack after the sink returns nil,
  attempts from the stream entry, stop on context cancel; `runner_test.go` (ack-after-write order,
  handler error leaves the entry pending, stop drains, bounded concurrency observed).
- `internal/jobs/provider/handler.go` — the handler's `Payload`, the `Sink` interface
  (`Store(ctx, Record) error`), and the fixture sink for tests; the idempotency test publishes
  twice and proves one write, with the sink's unique key standing in for the application's.
- `internal/config/config.go` — `applications[].pipelines[]`; `config_test.go` extended.
- `packages/laravel/src/Jobs/JobPublisher.php`, provider wiring and
  `tests/JobPublisherTest.php` (envelope shape, idempotency key required, publish failure
  surfaces).
- `tests/integration/jobs_test.go` (behind `GOHORIZON_E2E=1`) — publish, execute, ack, and a
  duplicate delivery that leaves one write.

**1b — the MariaDB sink.** Adds `go-sql-driver/mysql` (the one dependency this design needs,
requested separately), a bounded pool, batch upsert with the unique source key, deadlock retry with
jitter, and the crash-after-commit-before-ack test from §5. Its tests need a MariaDB instance, so
it belongs in the acceptance job rather than `go test ./...`.

## 7. What is still open, and does not block Phase 1

- **Provider rate limits, circuit breaking, cooldowns** — Phase 3, after the pipeline stages exist.
- **Pipeline stages and backpressure** — the second increment; 1a proves the contract first.
- **Batch sizing and writer concurrency** — benchmark work (§8), not a design decision.
- **Licence and edition boundary** (§15.7) — a product-owner decision; no code touches it.
- **Benchmarks against the reference workloads** — no NestJS or Talkwalker repository is available
  here, so §14 stays unverified context.

## 8. What this audit did not establish

- No MariaDB workload, no NestJS/Discord/Talkwalker repository was available, so §14 is unverified
  context, not findings.
- No throughput claim is made: no benchmark ran.
- The Laravel package's PHPUnit suite and the browser suite were not run in this session; CI ran the
  latter on the parent commit.
