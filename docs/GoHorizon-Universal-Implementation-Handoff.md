# GoHorizon — Repository-Aware Implementation Handoff

**Purpose:** Continue the existing GoHorizon implementation from its actual repository state and evolve it towards a universal queue operations and worker orchestration platform.

**Audience:** The coding agent currently working on GoHorizon  
**Repository:** `Touchflows/gohorizon`  
**Target documentation location:** `docs/`  
**Status:** Strategic direction confirmed; repository progress audit required before implementation  
**Date prepared:** 26 November 2026

---

## 1. Critical instruction to the coding agent

This is a continuation handoff, **not a greenfield rewrite specification**.

Before changing code, inspect the current repository, Git history, documentation, tests, build configuration and working tree. Establish what is already implemented, what is partially implemented, what is planned, and what is missing.

Do not assume that the architecture or file structure suggested in this document already exists. Do not replace working code merely to match the illustrative structure below. Preserve existing conventions and decisions unless there is concrete evidence that they prevent the confirmed product direction.

The repository audit is the first deliverable. Only after the audit should you produce an evidence-based implementation plan and begin the highest-priority next task.

If the working tree contains user changes, preserve them. Do not reset, clean, force-checkout, or overwrite unrelated work.

## 2. Confirmed product direction

GoHorizon is intended to become a **universal queue operations and worker orchestration platform**.

The product should provide a coherent operational control plane for applications, message brokers, queues, workers, executions and operational policies across multiple languages and runtimes.

The confirmed strategic choices are:

| Area | Direction |
|---|---|
| Product | Universal queue operations and worker orchestration platform |
| Project | GoHorizon |
| Repository | `Touchflows/gohorizon` |
| Backend | Go |
| Dashboard | React |
| Initial deployment model | Single deployment |
| Initial broker | Redis |
| Second broker | RabbitMQ |
| Initial framework integration | Laravel, targeting Laravel 13 |
| Longer-term runtimes | Go, Python, Node.js and other integrations |
| Persistence | Retain the existing working choice initially; SQLite is the preferred initial option if consistent with the repository |
| Metrics | Prometheus-compatible export |
| Telemetry | Internal event model; OpenTelemetry compatibility where useful |
| Deployment | Linux, with systemd support where appropriate |

“Single deployment” means the initial GoHorizon control plane is deployed as one service/instance. It does **not** mean it can only manage one application, one broker, one queue or one worker group.

Laravel is the first-class entry point and compatibility target. The architecture must not permanently couple the core to Laravel, PHP or Redis.

## 3. Product boundaries and non-goals

GoHorizon is an **operations/control plane**, not a replacement message broker.

It should:

- Discover and monitor supported brokers and queues.
- Observe and manage worker processes where integration permits.
- Present a unified view of applications, brokers, queues, worker groups, workers, messages and executions.
- Collect operational telemetry and historical metrics.
- Apply runtime- and broker-appropriate operational policies.
- Expose a stable, documented management API.
- Support language-specific SDKs and framework integrations over time.

It should not:

- Reimplement Redis, RabbitMQ, Kafka or SQS.
- Force all broker semantics into a lowest-common-denominator abstraction.
- Execute arbitrary application jobs inside the GoHorizon control-plane process.
- Rewrite Laravel job execution in Go or break Laravel compatibility.
- Claim exactly-once execution across arbitrary brokers and runtimes.
- Implement every broker or language before the initial Redis/Laravel product is solid.

The broker remains responsible for its native message delivery semantics. The application remains responsible for business-level idempotency.

## 4. Required repository audit — do this first

Inspect, at minimum:

1. Repository status and branch:
   - `git status --short --branch`
   - recent commits and relevant history
   - uncommitted changes (read only; preserve them)
2. Top-level files and directory structure.
3. Existing architecture and implementation documentation.
4. Go modules, package boundaries, build scripts and dependency versions.
5. Backend entry points, configuration, API routes and persistence layer.
6. Existing Redis integration and queue semantics.
7. Worker supervisor, process lifecycle, restart and shutdown logic.
8. React application structure, routes, state management and API client.
9. Laravel integration/package, if present.
10. Metrics, event handling, logging and health checks.
11. Unit, integration, contract, end-to-end and acceptance tests.
12. CI workflows, linting, formatting, security checks and release/deployment files.
13. TODOs, FIXMEs, stubs, placeholders and incomplete feature flags.

Run the existing test/build/lint commands where feasible. Record commands and actual outcomes. Do not report a test as passing unless it was run successfully.

### Audit report format

Create a concise progress matrix:

| Area | Status | Evidence (paths/tests/commits) | Gap or risk | Recommended next action |
|---|---|---|---|---|
| Go core | Not assessed | | | |
| Redis adapter | Not assessed | | | |
| Worker supervision | Not assessed | | | |
| Laravel integration | Not assessed | | | |
| React dashboard | Not assessed | | | |
| API | Not assessed | | | |
| Persistence | Not assessed | | | |
| Metrics/telemetry | Not assessed | | | |
| Security | Not assessed | | | |
| Tests/CI/deployment | Not assessed | | | |

Use evidence-based statuses such as **complete**, **partial**, **not started**, **blocked**, or **needs verification**. Distinguish code that exists from code that is tested and operational.

At the end of the audit, identify:
- The actual current milestone.
- The next smallest useful implementation slice.
- Existing code that should be preserved.
- Any architectural changes required now versus later.
- Any decisions that genuinely require product-owner input.

Do not stop after writing the audit: proceed with the next safe, high-priority task unless blocked by a decision or missing dependency.

## 5. Target architecture

The following is the intended direction. Adapt it to the repository's existing structure rather than mechanically imposing these names.

### 5.1 Separate the core from integrations

Keep these responsibilities distinct:

**GoHorizon core/control plane**
- Domain model and application registry.
- Broker and runtime registration.
- Worker group and worker lifecycle coordination.
- Policy evaluation and orchestration.
- Telemetry ingestion and aggregation.
- Historical metadata and metrics persistence.
- Authentication, authorization and audit events.
- Versioned management API.

**Broker adapters**
- Redis initially.
- RabbitMQ second.
- Other brokers only when justified.

**Runtime/process adapters**
- Locally supervised processes.
- Externally managed workers reporting telemetry.
- Native Go workers and SDK integrations.

**Framework integrations**
- Laravel first.
- Other frameworks later.

**Observability integrations**
- Prometheus export.
- OpenTelemetry-compatible traces/metrics/log correlation where appropriate.

A broker adapter must not contain Laravel-specific job execution logic. A Laravel integration must not become the only way the core understands a worker.

### 5.2 Universal domain model

Use generic domain concepts, while preserving backend-specific details:

- **Application** — a product/service being operated.
- **Environment** — production, staging, development, etc.
- **Broker** — a configured broker connection.
- **Queue** — a logical destination; broker-native structures may be richer.
- **Worker group** — a policy and operational grouping of workers.
- **Worker instance** — one running consumer/process.
- **Message** — a broker-level message/delivery identity where available.
- **Execution** — one processing lifecycle observed by GoHorizon.
- **Attempt** — one execution attempt/redelivery attempt.
- **Failure** — an observed failed execution or broker-specific dead-letter state.
- **Policy** — scaling, concurrency, retry observation or operational rules.
- **Event** — a timestamped lifecycle or operational event.

Do not assume every broker exposes a stable globally unique message ID or the same attempt semantics. Represent unavailable or broker-specific data explicitly.

Keep **message**, **delivery**, **execution** and **attempt** distinct. One message may be delivered more than once and may result in multiple executions.

### 5.3 Capability negotiation

Every broker adapter must advertise supported operations and data. The core and UI must not assume that all brokers can perform the same actions.

Illustrative capability contract (adapt names and types to existing code):

```go
type BrokerCapabilities struct {
    QueueDepth         bool
    QueuePause         bool
    MessageInspection  bool
    MessagePublish     bool
    MessagePurge       bool
    DeadLettering      bool
    NativePriority     bool
    ConsumerPrefetch   bool
    ConsumerStatistics bool
}
```

The final contract should be more precise than a collection of booleans if the repository's design supports typed capability descriptors. Capabilities may need to distinguish read, write, administrative and destructive operations.

Examples:
- RabbitMQ has native acknowledgements, consumer prefetch, exchanges, bindings and dead-letter exchanges.
- Redis-backed Laravel queues have Laravel-specific reservation, retry and failed-job semantics.
- Kafka uses topics, partitions, consumer groups, offsets and lag.
- SQS uses visibility timeouts and receipt handles.

Do not pretend these are identical. A unified dashboard may present common concepts while exposing backend-specific details in dedicated views.

### 5.4 Runtime and framework separation

Support two integration modes:

1. **Managed worker:** GoHorizon starts and supervises a process, monitors it, and applies permitted lifecycle actions.
2. **External worker:** The application/process manager owns the process; the worker or SDK reports health and execution telemetry to GoHorizon.

Framework integration enriches the generic model. For example, Laravel can report job class, UUID, tags, queue, attempts, duration, exception and Laravel-specific failure details. A generic worker may report only message identity, execution status and duration.

Do not make GoHorizon responsible for executing arbitrary PHP, Python, Node.js or user application code inside its own process.

## 6. Redis and Laravel: first-class initial integration

Preserve and complete the existing Redis/Laravel implementation before broadening broker support.

The agent must first identify the exact queue driver and Laravel integration currently implemented. Do not assume all Laravel Redis queue details are directly observable through Redis alone.

Target capabilities, subject to what Laravel and the selected queue implementation expose:

- Register and identify Laravel applications/environments.
- Configure and validate Redis connections securely.
- Discover or configure relevant queues.
- Observe queue depth and relevant delayed/reserved state where reliable.
- Supervise Laravel worker processes if this is part of the current design.
- Track worker lifecycle, restarts, concurrency and health.
- Capture job lifecycle telemetry and execution duration.
- Expose failed jobs and retry information using Laravel-compatible mechanisms.
- Support graceful worker termination and safe restart.
- Preserve Laravel job semantics and compatibility.
- Provide useful queue and worker metrics.
- Provide clear diagnostics for unsupported or unavailable information.

### Laravel compatibility requirements

- Verify the actual target Laravel version and PHP versions from repository metadata.
- Keep package dependencies and service-provider integration compatible with the supported Laravel version.
- Use Laravel's documented queue lifecycle hooks/events where possible.
- Avoid relying on undocumented internal APIs without tests and a compatibility note.
- Never silently alter the application's queue configuration.
- Never purge, retry, delete or release jobs without explicit user action and authorization.
- Document limitations where a Horizon feature is not implemented or cannot be reproduced safely.

## 7. RabbitMQ: second broker integration

Do not start RabbitMQ until the audit confirms the core contracts are sufficiently stable. If the Redis implementation is still incomplete, finish the necessary abstraction seams first without speculative overengineering.

RabbitMQ integration should expose, as appropriate:

- Connection health and broker metadata.
- Vhosts.
- Exchanges and exchange types.
- Bindings and routing keys.
- Queues and queue properties.
- Ready and unacknowledged message counts.
- Consumer counts and consumer details.
- Acknowledgement/redelivery-related telemetry where observable.
- Dead-letter exchange and queue configuration visibility.
- Consumer prefetch visibility/configuration where GoHorizon owns the consumer.
- Broker-specific operational warnings.

Important boundaries:

- Do not claim that GoHorizon can inspect arbitrary message payloads safely by default.
- Do not silently consume messages merely to inspect them.
- Distinguish broker queue statistics from application execution telemetry.
- Do not acknowledge or reject messages on behalf of an application consumer.
- For GoHorizon-managed consumers, define clearly which runtime owns acknowledgement and failure handling.
- Treat destructive operations (purge, delete, requeue-all, etc.) as privileged, explicitly confirmed actions and audit them.

RabbitMQ should be the first validation that the broker abstraction is genuinely useful rather than Redis-shaped.

## 8. Worker orchestration and scaling

Separate three concerns:

### Process supervision
- Start/stop/restart permitted managed processes.
- Detect exits and crashes.
- Apply bounded restart/backoff policies.
- Support graceful shutdown.
- Track PID, start time, exit status, CPU and memory where available.
- Avoid orphan processes.
- Apply least-privilege execution and safe command construction.

### Queue-aware orchestration
- Observe backlog, throughput, queue latency and worker health.
- Evaluate min/max worker limits and scaling policies.
- Record scaling decisions and reasons.
- Prevent oscillation with cooldowns, hysteresis and bounded changes.
- Expose recommendations separately from automatically applied actions.

### Runtime-specific controls
- Laravel worker lifecycle and Laravel-compatible balancing.
- RabbitMQ consumer concurrency and prefetch.
- Generic external worker health and telemetry.
- Do not apply a Redis/Laravel balancing algorithm universally.

Start with predictable, testable policies. Avoid an opaque “AI autoscaler” or complex predictive scaling in the initial release.

## 9. Persistence, events and telemetry

Retain the existing persistence implementation if it is sound. If SQLite is used, it is suitable for the initial single-deployment control plane, but keep storage access behind repository interfaces where that is already natural.

GoHorizon stores operational metadata, telemetry and history; it is not a second message broker.

Potential persistent records:
- Applications and environments.
- Broker connection metadata (not plaintext secrets).
- Worker groups and policies.
- Worker lifecycle history.
- Execution/attempt summaries.
- Failures and operational events.
- Audit records.
- Aggregated historical metrics.

Use an internal event model for lifecycle events such as:

```text
WorkerStarted
WorkerStopped
WorkerCrashed
WorkerRestarted
MessageReceived
ExecutionStarted
ExecutionSucceeded
ExecutionFailed
MessageRedelivered
QueueDepthChanged
ScalingDecisionMade
```

This list is illustrative; align names and schemas with existing code.

Use bounded queues/backpressure for internal event ingestion. Decide which events require durable persistence and which can be aggregated or dropped under load. Do not rely on an in-memory event bus as the sole source of historical truth.

Metrics should distinguish:
- Queue depth/backlog.
- Ready versus unacknowledged messages where supported.
- Deliveries versus executions.
- Execution attempts.
- Success/failure counts.
- Processing throughput.
- Queue wait time and execution duration.
- Worker uptime, restarts and resource usage.
- Scaling decisions.

Prometheus metric labels must avoid unbounded cardinality (for example, do not label every metric with arbitrary message IDs, exception text or user-controlled values).

## 10. API, live updates and SDKs

Preserve existing API conventions. If an API exists, audit and evolve it rather than creating a parallel one.

Target:
- Versioned REST management API.
- OpenAPI specification.
- Server-Sent Events or WebSockets for live dashboard updates, choosing one based on the existing implementation and requirements.
- Webhooks only when justified by a real use case.
- Language SDKs for worker instrumentation.

Illustrative resource areas:

```text
/api/v1/applications
/api/v1/brokers
/api/v1/queues
/api/v1/workers
/api/v1/executions
/api/v1/failures
/api/v1/policies
/api/v1/events
/api/v1/metrics
```

Broker-specific resources may be exposed under broker-specific subresources, while common management concepts remain generic.

Define stable schemas, authentication, authorization, error formats, pagination and compatibility policy. Do not expose secrets in API responses.

### Worker telemetry protocol

Define a documented, language-neutral protocol before building multiple SDKs. It should include:
- Protocol version.
- Worker identity and registration.
- Application/environment identity.
- Runtime and SDK version.
- Heartbeats and health.
- Execution start/finish/failure.
- Message correlation identifiers where available.
- Timing and safe metadata.
- Authentication and credential rotation.
- Retry/reconnect and backpressure behaviour.

Use authenticated transport. Scope credentials to the application/environment/worker permissions needed. Protect against replay where relevant. Do not accept arbitrary process commands through the telemetry endpoint.

Build the Laravel integration first. Add a Go SDK when the protocol is stable enough to test. Python and Node.js can follow.

## 11. React dashboard direction

Preserve the current visual system, component library and routing conventions.

The product should progressively provide:

1. **Global overview:** applications, brokers, queues, backlog, throughput, failures and health.
2. **Application/environment view:** all related brokers, queues and worker groups.
3. **Broker explorer:** generic connection health plus backend-specific resources.
4. **Queue view:** backlog, throughput, latency, consumers/workers and supported actions.
5. **Worker fleet:** groups, instances, runtime, process health, restarts and resource usage.
6. **Execution explorer:** message/execution correlation, attempts, duration, failures and available metadata.
7. **Policies:** scaling configuration, limits, cooldowns and decision history.
8. **Audit/diagnostics:** operational actions and integration errors.

The UI must use capability information from the API to hide or disable unsupported operations and explain why they are unavailable.

Do not display invented or inferred broker metrics as if they were measured values. Clearly distinguish “unknown”, “unsupported”, “not collected” and zero.

## 12. Reliability and security requirements

### Delivery and execution semantics

- Respect native broker delivery semantics.
- Assume at-least-once processing where applicable.
- Do not promise exactly-once execution.
- Make duplicate delivery/redelivery visible when the backend exposes it.
- Leave business-level idempotency to applications.
- Ensure management actions are idempotent where possible.

### Worker ownership and recovery

For managed worker groups:
- Define exclusive ownership.
- Use leases/heartbeats if needed by the actual deployment architecture.
- Prevent stale controllers from applying actions after losing ownership (fencing tokens where multi-controller operation is introduced).
- Recover cleanly after GoHorizon restarts.
- Avoid duplicate supervisors and orphan processes.
- Bound restart loops and expose crash-loop state.

Do not build distributed consensus or multi-node coordination prematurely for the single-deployment milestone. Keep the design honest about single-instance limitations.

### Security baseline

- Authentication and RBAC.
- Separate read-only monitoring, worker-control and broker-administration permissions.
- Encrypt broker credentials at rest if persisted.
- Redact secrets from logs, errors and API responses.
- TLS for remote telemetry and management endpoints where applicable.
- CSRF protection for cookie-authenticated dashboard sessions.
- Least-privilege process execution.
- Input validation and safe command construction (never shell-concatenate user input).
- Audit sensitive operations.
- Explicit confirmation and authorization for destructive operations.
- Secure defaults for network binding and first-run setup.

## 13. Testing strategy

Build on existing tests and CI. Do not replace the project's current test stack without reason.

Required layers:

### Unit tests
- Domain model and state transitions.
- Capability negotiation.
- Policy evaluation.
- Event validation and aggregation.
- Worker lifecycle and restart policy.
- Authorization decisions.

### Adapter contract tests
Create reusable contract tests for broker adapters. They should test the operations and semantics each adapter claims to support, while allowing backend-specific tests for non-common behaviour.

Do not require every adapter to implement unsupported capabilities merely to pass a universal test suite.

### Integration tests
- Redis adapter against a real test Redis service.
- Laravel integration against supported Laravel/PHP versions.
- RabbitMQ adapter against a real test RabbitMQ service when introduced.
- Process supervision with controlled test child processes.
- Persistence migration and recovery.
- API authentication and authorization.

### Failure/recovery tests
- Broker unavailable at startup.
- Broker disconnect/reconnect.
- Worker crash and restart.
- Graceful shutdown.
- GoHorizon restart during active work.
- Invalid credentials.
- Telemetry client reconnect and backpressure.
- Stale worker/heartbeat handling.
- Destructive operation authorization.

### Frontend tests
- Capability-driven UI.
- Loading, empty, stale and error states.
- Live update reconnect.
- Permission-dependent controls.
- Clear display of unknown/unsupported values.

Record actual test commands and results in the handoff progress update.

## 14. Phased delivery plan

The repository audit determines which work is already complete. Do not repeat completed tasks.

### Phase 0 — Audit and architecture seams
- Complete the repository audit.
- Document the actual architecture and current progress.
- Identify the next safe vertical slice.
- Define or refine domain concepts and adapter boundaries only where needed.
- Introduce capability negotiation before adding a second broker.
- Add contract tests for existing Redis behaviour.
- Preserve existing working functionality.

**Exit criteria:** The agent can explain the current system with file-level evidence; existing tests pass; the Redis implementation is represented behind a stable, tested boundary; no speculative rewrite has occurred.

### Phase 1 — Complete the Redis/Laravel product
- Finish the current Redis integration.
- Complete Laravel integration and supported-version tests.
- Complete worker lifecycle/supervision if in scope.
- Complete queue and execution monitoring.
- Complete essential dashboard flows.
- Implement security and operational safeguards.
- Document installation, configuration, upgrades and limitations.

**Exit criteria:** A user can install GoHorizon, connect a Laravel application using Redis, monitor its queues and workers, and perform supported operations safely. The workflow is covered by repeatable integration/acceptance tests.

### Phase 2 — Universal runtime protocol
- Finalize language-neutral telemetry schema.
- Implement worker registration and heartbeat.
- Implement execution lifecycle ingestion.
- Document authentication and credential scope.
- Build the first non-Laravel integration (preferably Go SDK).
- Display external workers in the dashboard.

**Exit criteria:** A non-Laravel worker can report health and execution telemetry and appear correctly alongside Laravel workers without special-casing the dashboard.

### Phase 3 — RabbitMQ
- Implement RabbitMQ connection management and monitoring.
- Model exchanges, bindings, queues and consumers without distorting the generic model.
- Expose ready/unacknowledged counts and relevant broker-native details.
- Add consumer instrumentation/management according to explicit ownership.
- Implement RabbitMQ-specific contract and integration tests.
- Validate that the dashboard handles capability differences correctly.

**Exit criteria:** GoHorizon can monitor Redis/Laravel and RabbitMQ workloads in one deployment, accurately displaying shared concepts and broker-specific semantics.

### Phase 4 — Further integrations
Only after the above is stable, evaluate Kafka, SQS and additional runtimes based on actual demand and adapter quality.

### Phase 5 — Advanced orchestration
- More advanced scaling policies.
- Alerting and notifications.
- Longer-term analytics.
- Optional PostgreSQL persistence if real deployment needs justify it.
- Multi-control-plane/high-availability operation only with a dedicated design.

## 15. Suggested repository structure (illustrative only)

Do not force a large directory reorganization. If useful, the eventual separation may resemble:

```text
cmd/
internal/
  core/
  adapters/
    broker/
      redis/
      rabbitmq/
    runtime/
    framework/
      laravel/
    observability/
  supervisor/
  orchestrator/
  telemetry/
  storage/
  api/
  auth/
sdk/
integrations/
  laravel/
web/
docs/
migrations/
deployments/
tests/
```

Keep existing paths if they already express these boundaries clearly. Prefer small, incremental refactors with tests over broad file moves.

## 16. Required implementation workflow

For each milestone or vertical slice:

1. Inspect the relevant implementation and tests.
2. State the observed current behaviour and exact gap.
3. Identify the smallest coherent change.
4. Update or add tests before/alongside implementation.
5. Implement without breaking existing supported behaviour.
6. Run focused tests, then the broader relevant suite.
7. Run formatting, linting, type checks and build commands used by the repository.
8. Update documentation and configuration examples.
9. Summarize changed files, decisions, test results and known limitations.
10. Update the progress matrix and identify the next task.

Do not claim compatibility based solely on dependency metadata. Verify by building and testing against the actual supported versions.

## 17. Deliverables expected from the coding agent

First:
- Repository audit/progress matrix.
- Current architecture summary with file references.
- Prioritized next-step plan.
- Explicit list of existing functionality to preserve.

Then, as implementation proceeds:
- Small, tested code changes.
- Updated architecture and integration documentation.
- API/protocol specifications.
- Reproducible tests.
- Deployment/configuration documentation.
- Updated progress report with evidence.

The agent should keep this handoff current as implementation decisions are made. If a proposed requirement conflicts with existing tested behaviour, explain the conflict and recommend a migration rather than silently breaking compatibility.

## 18. Definition of success

GoHorizon succeeds at its initial universal-platform milestone when:

1. The existing Laravel/Redis workflow remains functional and documented.
2. The core is not coupled to Laravel or a specific broker.
3. Broker capabilities and differences are represented explicitly.
4. Worker lifecycle and execution telemetry can be modelled independently of the broker.
5. A second runtime can report telemetry through a stable protocol.
6. RabbitMQ can be integrated without rewriting the core or misrepresenting its semantics.
7. The React dashboard presents multiple applications and broker types coherently.
8. Security, recovery and operational actions are tested.
9. The project remains straightforward to deploy as a single GoHorizon service.

---

## 19. Progress update — 2 December 2026

**Milestone:** Phase 0 audit is done (the repository is described by its own ADRs and README);
Phase 1's Redis/Laravel supervision, API, dashboard and Prometheus export are working and covered by
CI. The current thread is operational hardening of lock ownership — the failure mode where an
instance loses the pool, drains and exits in seconds, which alerting written against live gauges
could not see.

**Shipped (each commit passes `gofmt`, `go vet`, the supervisor/api/redis unit tests and
`promtool check rules` + `promtool test rules`):**

| Commit | Change |
|---|---|
| `9fa5a25` | `lock.last_confirmed_at` and `lock.unconfirmed_renewals`; `GoHorizonSupervisorLockUnconfirmed` is the alert with time to act in |
| `705c49b` | `started_at`, `gohorizon_process_start_time_seconds`, `GoHorizonSupervisorRestartLoop`; three promtool cases |
| `11ca7a0` | the restart-loop rehearsal measurements in ADR 0014 and the runbook |
| `2b63ad3` | durable loss record in Redis (`lock.loss_count`, `lock.last_loss_at`, `lock.last_loss_reason`), read at startup; `GoHorizonSupervisorLockLost` reads the recorded instant with a one-minute hold; three loss tests and three promtool cases |
| `c0bb509` | the record write starts at the fence and runs beside the drain, so a Redis silence does not delay the workers' stop |
| `d33a673` | `Run` joins the write before returning; `TestRunWaitsForTheLossRecordBeforeReturning`, whose joint removal makes the test fail |
| `82bc18b` | the confirmation timestamp is documented as read-only-for-operators, and the two rehearsals are recorded |

**Measured, not claimed.** Three rehearsals against throwaway Prometheus 3.16 / Alertmanager 0.28
with a five-second scrape:

1. 21 two-second drains: the held-gauge page caught 5 of 21 and resolved within five seconds.
2. A loss entirely between two failed scrapes: every sample read `lock_held=1`, `up` was down for
   eight seconds, and the durable rule still fired a minute after the loss.
3. A fence with Redis silent: four failed renewals over forty seconds, `renewal has not confirmed
   ownership for 50s`, three failed record attempts and the log line `could not record the
   supervisor lock loss; this exit leaves no durable trace`. No loss metric ever held a value and
   `GoHorizonSupervisorLockLost` never fired; `GoHorizonSupervisorLockUnconfirmed` paged six times
   and `up` went 0.
4. A SIGKILL at the fence: Redis frozen with `SIGSTOP` (memory kept), the supervisor killed the
   instant the fence line appeared, `wait` 137. The log stopped at the fence line with no
   `could not record` line and no drain line; no loss sample was ever exposed; `up` went 0; only
   `GoHorizonSupervisorLockUnconfirmed` paged. Redis resumed with its marker key intact and no loss
   key, and a supervisor restarted against it published `lock.loss_count` 0 with no `last_loss_at`.
5. Six two-second lives phased inside a thirty-second scrape interval: both scrapes in the window
   failed (`up` 0 at each), no `gohorizon_process_start_time_seconds` sample was recorded,
   `changes()` over fifteen minutes read 0 and `GoHorizonSupervisorRestartLoop` never appeared. The
   six losses the lives recorded did page: `GoHorizonSupervisorLockLost` fired and was delivered
   three times, and a later sixty-second life gave the start series its first sample with zero
   changes.
6. The launch count moved from inference to fact: `starts` in the same durable hash, incremented in
   `Run` before the lock is attempted, published as `gohorizon_supervisor_starts_total` (and
   `starts` in health), with `GoHorizonSupervisorRestartLoop` now `increase(...[15m]) >= 3`. Five
   promtool cases cover a launch a minute, a jump of five between two scrapes, a flat total, two
   starts, and the pinned residual (a first sample that is already the total). `tests/rehearsal`
   (build tag `rehearsal`) replays three of the gaps against real Prometheus and Alertmanager:
   short lives leave one start sample and no delta while the record pages, a bracketed burst reads
   as five, and a loss between scrapes fires and is delivered.
7. The fixture now covers all five gaps: the unrecordable fence and the SIGKILL at the fence run the
   real command against a real Redis. The fence pages through `GoHorizonSupervisorLockUnconfirmed`
   with the loss record empty and `GoHorizonSupervisorLockLost` quiet; the kill dies by SIGKILL on
   the fence line with no drain and no failed-write line, no record, and a restart reading
   `loss_count` 0. Silence is a TCP proxy that drops the supervisor's bytes: a `SIGSTOP`ped Redis
   applies its socket buffer on resume, which the fixture caught as a record that existed anyway.

A live Prometheus and Alertmanager are reported to be running on a host called `ns3086`; that name
does not resolve from the rehearsal machine and is not in the SSH configuration there, so the third
rehearsal ran on local throwaway instances. Re-running items 2 and 3 against that stack is the next
verification step once its address is available.

**Proven limits, stated rather than hidden:** a fence Redis does not answer leaves no record (covered
by the unconfirmed alert and by `up`, not by the loss rule); a SIGKILL during the drain loses the
record and even the log line that would have explained it, because no join runs (rehearsed: the
resumed Redis held nothing and the next start reported `loss_count` 0); `changes()` undercounts a loop
that lives entirely between two failed scrapes (rehearsed: six lives inside one interval left no sample and no change, so the restart alert
stayed quiet and the recorded losses were the page). A working plan with the same numbers is in
`PLAN.md`.

## Final instruction

**Start by auditing the repository. Do not start by implementing RabbitMQ, restructuring the project, or rewriting the existing Redis/Laravel path.**

Use repository evidence to determine the actual next task. The strategic destination is universal; the implementation path must be incremental, test-driven and grounded in the code that already exists.
