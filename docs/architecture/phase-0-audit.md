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

## 5. Recommended first vertical slice

§17's slice is the right one, but it lands on the MariaDB dependency. Two steps, smallest safe
first:

**Slice A (no new dependencies): the contract, proved end to end against the existing SQLite store.**

1. Laravel publishes one versioned envelope to a new `…:jobs:{pipeline}` stream.
2. A native runner in the GoHorizon process claims it from a consumer group.
3. A registered handler consumes a deterministic fixture payload.
4. The handler writes an idempotent result row into the existing SQLite store (a `job_results` table
   keyed by `idempotency_key`, alongside the metrics tables).
5. The runner acknowledges only after that write commits.
6. A duplicate-delivery test publishes the same envelope twice and proves one result row.
7. `tests/integration` (PHP supervision) is untouched and still passes.

Why this ordering: it proves the parts that are hard to change later — protocol shape, claim/ack
ordering, duplicate suppression — without deciding where application data lives. Slice A′ then
replaces step 4 with a MariaDB writer behind the same `Sink` interface.

**Slice A′ (needs approval): the same slice with MariaDB** — driver, bounded pool, batch upsert,
unique source key, deadlock retry, plus the crash-after-commit-before-ack test from §5.

## 6. Exact proposed files and tests (Slice A)

- `internal/jobs/envelope.go` — protocol v1 type, `Validate()` (required fields, payload size cap,
  idempotency key shape), `Version` constant.
  `internal/jobs/envelope_test.go` — round-trip, missing field, unknown version, oversized payload.
- `internal/redis/keys.go` — `Jobs(pipeline string)`, `JobsGroup(pipeline string)`, plus the segment
  validation; `internal/redis/keys_test.go` extended (it asserts the full key set today).
- `internal/redis/jobs.go` — ensure-group, read-new, `XAutoClaim` pending, ack; implemented against
  `*redis.Client` and covered through the small interface the runner takes.
- `internal/jobs/runner.go` — bounded pool, handler registry `map[string]Handler`, ack after
  `Sink` returns nil, attempts counted from the stream entry, stop on context cancel.
  `internal/jobs/runner_test.go` — fake stream: ack-after-write ordering, handler error leaves the
  entry pending, stop drains in-flight work, bounded concurrency observed.
- `internal/jobs/ledger.go` — `job_results(idempotency_key PRIMARY KEY, job_id, pipeline, finished_at,
  payload_hash)`, `INSERT … ON CONFLICT DO NOTHING`, idempotent by construction.
  `internal/jobs/ledger_test.go` — same key twice writes once; different keys write twice.
- `internal/metrics/store.go` — migration for the new table (additive, no change to existing tables).
- `cmd/gohorizon/main.go` — `jobs run -config …` subcommand (or a `runtimes` block; see question 3).
  `cmd/gohorizon/main_test.go` — argument parsing, refusal without a pipeline.
- `packages/laravel/src/Jobs/JobPublisher.php` + `GoHorizonServiceProvider` wiring —
  `GoHorizon::dispatch('handler', $payload)->onPipeline('…')->idempotent($key)` publishing the
  envelope with `XADD`.
  `packages/laravel/tests/Jobs/JobPublisherTest.php` — envelope shape, idempotency key required,
  publish failure surfaces.
- `tests/integration/jobs_test.go` (behind `GOHORIZON_E2E=1`) — Laravel publishes, the native runner
  executes, health/metrics show the run, duplicate delivery leaves one row.

## 7. Questions that genuinely block implementation

1. **MariaDB connection ownership.** Slice A′ makes GoHorizon an execution-plane participant holding
   application DB credentials. Is that approved, or should the sink be an application-provided HTTP
   endpoint (no DB access)?
2. **Where the idempotency ledger lives.** In the application DB it commits with the business write;
   in GoHorizon's SQLite it cannot be atomic with it, so a crash window returns. §5 wants the
   application write idempotent; which store is authoritative?
3. **Configuration shape.** A new `applications[].runtimes[]` block, or a separate `gohorizon jobs run`
   invocation? §3.1 keeps the hot path out of the control-plane API, which argues for a separate
   process, but the lock and the fence live in the service.
4. **Redis durability policy for a job stream** (AOF/RDB, `maxmemory-policy`): `docs/runbook.md`
   documents Redis for coordination and telemetry, not for work that cannot be recreated.
5. **Producer API and versioning.** Does `gohorizon/laravel` gain the job publisher (one package,
   two capabilities), or does the transport become its own package?
6. **Whether the native runtime is in scope for the current milestone at all** — README and ROADMAP
   put the adapter work before any Go worker runtime, and the licence boundary (§15) is unresolved.

## 8. What this audit did not establish

- No MariaDB workload, no NestJS/Discord/Talkwalker repository was available, so §14 is unverified
  context, not findings.
- No throughput claim is made: no benchmark ran.
- The Laravel package's PHPUnit suite and the browser suite were not run in this session; CI ran the
  latter on the parent commit.
