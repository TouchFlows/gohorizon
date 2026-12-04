# Agent Handoff: GoHorizon — Multi-Language Execution Platform, Ingestion Pipelines and Product Model

**Project:**
[TouchFlows/GoHorizon](https://github.com/touchFlows/gohorizon)\
**Repository expected on the development machine:**
`/mnt/projects/touchflows.com/gohorizon`\
**Document purpose:** Technical direction and implementation handoff for
evaluating and incrementally adding native Go execution for
high-throughput pipelines produced by Laravel and Node.js applications,
and for considering a sustainable Community Edition / Licensed Edition
product model.

> **Status:** This document is an architectural proposal and work brief,
> not evidence that any of the proposed capabilities exist. The
> receiving agent MUST inspect the repository, current branch, working
> tree, tests, documentation and Git history before proposing or
> changing implementation. Verify every statement about current code. Do
> not overwrite or discard existing work.

------------------------------------------------------------------------

## 1. Context and objective

The user has at least two candidate production workloads:

**Workload A — Laravel ingestion:**

1. Call external APIs.
2. Fetch and paginate data.
3. Pass retrieved data through processing/transformation stages.
4. Persist the resulting data into MariaDB.

This is a mixed network-I/O, processing and database workload. Throughput
is the main concern and concurrency is already in the hundreds.

**Workload B — NestJS / Discord / Talkwalker:**

1. A NestJS application maintains Discord guild event ingestion,
   listening for messages and reactions.
2. Events are passed through a BullMQ-based transformation pipeline.
3. Transformed records are accumulated into batches.
4. Batches are upserted into Talkwalker through its API.

This workload combines long-lived event acquisition, bursty event
traffic, transformations, deduplication, batching and a rate-limited
external API. The Discord listener currently belongs to NestJS and is
not an assumed migration target.

The goal is to determine and implement a safe, measurable path to run
suitable execution and pipeline workloads in GoHorizon, while allowing
Laravel and NestJS to remain application-specific producers and event
listeners.

The desired result is **not a wholesale Laravel rewrite** and **not a
replacement of the existing Laravel worker-supervision functionality**.

The proposed product direction is additive:

-   Continue supporting managed Laravel/PHP queue workers.
-   Add a native Go execution runtime for suitable jobs and pipelines.
-   Keep GoHorizon's control plane responsible for lifecycle, policy,
    health, observability and operational management.
-   Keep the execution hot path out of the GoHorizon control-plane API.
-   Define a language-neutral job contract so Laravel is the first
    producer, not a permanent protocol dependency.

GoHorizon is a WIP project with a broader ambition to support Laravel
and other application ecosystems. Preserve that generality in domain and
protocol design, without prematurely implementing every future
integration.

## 2. Known project context --- verify against repository

Prior project discussions describe GoHorizon as having or targeting:

-   Go backend and process supervision.
-   React dashboard.
-   Redis as the initial queue/broker integration.
-   Laravel 13 integration.
-   SQLite for operational/history storage.
-   Prometheus metrics.
-   Linux/systemd deployment.
-   Existing Laravel worker supervision and lifecycle management.

Prior discussions also described capabilities such as worker
lifecycle/crash recovery, Redis ownership/locking, job telemetry, queue
monitoring, authentication/sessions and dashboard views. These
descriptions are historical context only. **Inspect the current
repository and tests to establish what is actually implemented, tested,
documented and released.**

Do not assume: - Redis Streams are already used. - Existing Redis queue
semantics are suitable for Go-native jobs. - Existing worker lifecycle
abstractions are runtime-neutral. - The current schema or telemetry
model supports pipelines. - The Laravel integration already has a stable
producer API. - Any proposed interfaces or package paths below exist.

## 3. Architectural direction

### 3.1 Separate control plane and execution plane

Maintain a clear boundary:

**Control plane (GoHorizon):** - Applications, runtimes, queues and
pipeline configuration. - Runtime lifecycle and health supervision. -
Concurrency and resource policies. - Worker registration and status. -
Operational metrics and history. - API and dashboard. - Administrative
actions such as pause, drain, resume and stop.

**Execution plane:** - Receives and executes jobs. - Calls external
APIs. - Runs pipeline handlers. - Persists application data. -
Acknowledges or retries deliveries. - Emits telemetry without
synchronously calling the control plane for every job.

The control plane must not be in the per-job hot path. Workers should
communicate with the broker and destination database directly, using
configured credentials and policies.

### 3.2 Multiple runtime implementations

Explore a runtime abstraction that can represent at least:

1.  **Managed external runtime:** existing PHP/Laravel worker processes
    supervised by GoHorizon.
2.  **Native Go runtime:** GoHorizon-managed Go job execution, using
    goroutines and bounded worker pools.

Do not force both runtime types into an abstraction that loses important
differences. The abstraction should cover shared
lifecycle/health/capability concepts, while runtime-specific execution
details remain in their adapters.

Potential conceptual interface (illustrative only; adapt to existing
idioms):

``` go
type Runtime interface {
    Start(ctx context.Context) error
    Stop(ctx context.Context) error
    Health(ctx context.Context) HealthStatus
    Capabilities() RuntimeCapabilities
    Metrics() RuntimeMetrics
}
```

The receiving agent should first identify current supervisor
abstractions and determine whether an interface already exists or should
be extended.

### 3.3 Keep the first pipeline implementation simple

For the first native pipeline, prefer one Go runtime process with
bounded in-memory stages:

``` text
Laravel producer
      |
      v
GoHorizon job transport
      |
      v
Go execution runtime
      |
      +--> Fetch stage
      |
      +--> Transform/validate stage
      |
      +--> Persist/batch-write stage
      |
      v
MariaDB
```

Use bounded channels or equivalent backpressure-aware internal queues
between stages.

Do not introduce a separate durable broker queue between every stage in
the first iteration. Durable stage queues, independent stage deployments
or cross-process pipeline execution can be considered later if
measurements or recovery requirements justify them.

## 4. Language-neutral job protocol

Define a documented, versioned job envelope. The protocol must not
require Go consumers to deserialize Laravel's internal serialized job
representation.

An illustrative JSON envelope:

``` json
{
  "protocol_version": "1",
  "job_id": "01J...",
  "application": "example-app",
  "pipeline": "provider-ingestion",
  "handler": "provider.fetch-and-store",
  "provider": "provider-a",
  "idempotency_key": "provider-a:record:12345",
  "payload": {
    "record_id": "12345"
  },
  "limits": {
    "timeout_seconds": 120,
    "max_attempts": 5
  },
  "trace_id": "..."
}
```

This is a starting point, not a final schema. Specify and validate:

-   Protocol version and compatibility policy.
-   Stable job and delivery identifiers.
-   Application, queue and pipeline identity.
-   Handler identity and handler versioning strategy.
-   Payload encoding and size limits.
-   Provider/tenant/resource identity where rate limiting requires it.
-   Idempotency key semantics.
-   Deadline/timeout and retry policy.
-   Trace/correlation identifiers.
-   Scheduling/not-before time if supported.
-   Error classification and terminal-failure behavior.

Keep business payload separate from execution metadata.

### Laravel producer integration

Provide a Laravel-facing producer adapter/package API that publishes the
neutral envelope to a dedicated GoHorizon transport.

Illustrative API only:

``` php
GoHorizon::dispatch('provider.fetch-and-store', $payload)
    ->onPipeline('provider-ingestion')
    ->idempotent($idempotencyKey);
```

The final API should follow Laravel conventions and existing integration
design.

**Do not make Go consume Laravel's private/internal Redis queue
payloads.** Use a dedicated namespace and explicit protocol. Laravel
remains free to use its existing queues and workers for jobs that are
not migrated.

Consider a transactional outbox for jobs whose dispatch must be atomic
with a MariaDB business transaction. Do not claim atomic
database-plus-Redis publication without an outbox or equivalent
mechanism.

## 5. Broker and delivery semantics

Redis is the initial broker ecosystem, but broker details must remain
behind an abstraction consistent with GoHorizon's longer-term
multi-broker ambitions.

Evaluate Redis Streams consumer groups as a candidate for the Go-native
transport because they provide pending-entry tracking and explicit
acknowledgement. Do not assume Streams are automatically the right
answer: inspect current Redis integration, deployment constraints,
persistence configuration, recovery behavior and compatibility
requirements first.

The design must explicitly specify:

-   Claim/ownership semantics.
-   Visibility timeout or renewable lease.
-   Heartbeats and lease renewal.
-   Acknowledgement only after successful durable completion.
-   Recovery of abandoned/pending deliveries.
-   Retry scheduling and exponential backoff with jitter.
-   Maximum attempts.
-   Dead-letter/terminal failure handling.
-   Poison-message handling.
-   Graceful drain and shutdown.
-   Duplicate delivery behavior.
-   Fencing or another protection against a stale worker continuing
    after losing ownership.

Use **at-least-once delivery** as the practical baseline. Do not promise
exactly-once execution.

Acknowledge the classic failure window:

1.  A worker commits application data to MariaDB.
2.  The worker crashes before acknowledging the broker message.
3.  The message is redelivered.
4.  The operation runs again.

The application write path must therefore be idempotent. Use stable
source identifiers, unique constraints, idempotent upserts and, where
needed, a batch/checkpoint ledger.

## 6. Pipeline engine

### 6.1 Stages

Implement the first pipeline as three independently bounded stages:

**Fetch** - HTTP requests and connection reuse. - Pagination. - Request
deadlines and cancellation. - Per-provider concurrency limits. -
Per-provider request-rate limits. - Retry classification for transient
network/HTTP failures. - Response size limits. - Provider-specific
authentication/configuration through secure configuration references.

**Process** - Decode and validate. - Normalize and transform. -
Deduplicate/enrich as appropriate. - Apply bounded CPU concurrency. -
Avoid unbounded payload copies and buffers.

**Persist** - Bounded write queue. - Batch inserts/updates. - Prepared
statements where appropriate. - Transactions around logically consistent
batches. - Idempotent writes. - Bounded database concurrency. - Retry
transient DB errors safely.

Keep handlers and business transformations application-specific.
GoHorizon should provide execution primitives and policy rather than
becoming a generic ORM or absorbing each application's business rules.

### 6.2 Backpressure

Backpressure is a core requirement, not a later optimization.

If fetching is faster than processing or persistence, the system must
not accumulate unbounded in-memory data.

Use bounded stage queues and explicit high/low watermarks or equivalent
controls:

-   Persistence queue saturation slows processing.
-   Processing queue saturation slows fetching.
-   Fetching resumes/increases only when downstream capacity returns.

Expose queue occupancy, blocked time and stage throughput so bottlenecks
are diagnosable.

### 6.3 Provider-aware controls

Avoid a single global concurrency limit for all APIs.

Support policy dimensions such as:

-   Provider.
-   API credential/account.
-   Tenant/application, if applicable.
-   Endpoint or resource class where necessary.

Distinguish: - Concurrent in-flight requests. - Requests per
second/minute. - Provider-directed cooldown / `Retry-After`. -
Circuit-breaker state. - Retry budget.

A provider returning 429 must not cause unrelated providers to stall.

## 7. MariaDB persistence

MariaDB is the application database for the initial target workload.

Use Go's `database/sql` or an existing repository-approved abstraction.
Inspect current dependencies and conventions before selecting a driver
or adding one.

Principles:

-   Reuse a bounded connection pool per database configuration.
-   Do not open a new pool or connection per job.
-   Set explicit connection, idle-connection and lifetime limits.
-   Set query/transaction deadlines.
-   Monitor pool wait count and wait duration.
-   Reserve database capacity for Laravel/application traffic.
-   Batch writes where the data model allows it.
-   Keep transactions bounded and avoid enormous transactions.
-   Use unique source keys and idempotent upserts.
-   Retry deadlocks/transient errors with bounded backoff and jitter.
-   Do not retry permanent schema, validation or constraint errors
    blindly.

Do not assume a universal batch size. Benchmark batch size and writer
concurrency against actual row width, indexes, transaction duration,
MariaDB configuration and application contention.

Keep GoHorizon's operational/history database separate from the
application's MariaDB persistence concerns unless the current
architecture already has a deliberate reason otherwise.

## 8. Concurrency and scaling policy

The objective is sustained throughput and resource efficiency, not
maximum goroutine count.

Expose independent limits for: - Active jobs. - In-flight HTTP
requests. - Processing tasks. - Concurrent DB batches. - Per-provider
rate and concurrency. - Per-pipeline memory/buffer budgets.

Initial benchmark-only starting point (must be tuned, not shipped as a
universal default):

  Setting                     Experiment value
  ------------------------- ------------------
  Fetch concurrency                        100
  Processing concurrency                    16
  DB batch writers                           4
  Batch size                       200 records
  Fetch-stage queue                        500
  Processing-stage queue                   200
  Persistence-stage queue                  100

These values are hypotheses for a controlled benchmark. They are not
production recommendations and should not be hardcoded.

Implement static, explicit limits first. Adaptive concurrency is a later
enhancement, after reliable telemetry and safety bounds exist.

Any adaptive controller must: - Have hard minimum and maximum bounds. -
Respect provider rate limits. - Respect DB connection budgets. - React
to queue saturation and DB pool wait. - Avoid oscillation (use
smoothing, cooldowns and hysteresis). - Be observable and disableable. -
Never exceed configured safety ceilings.

## 9. Observability and dashboard

Extend the existing GoHorizon observability model rather than creating a
parallel telemetry system.

Add pipeline/stage concepts only where they fit the existing domain
model cleanly.

Minimum metrics:

**Throughput** - Jobs received, started, completed and failed per
second. - Records fetched, processed and persisted per second. -
End-to-end job duration.

**Queues and stages** - Queue depth and oldest-message age. - Stage
queue occupancy. - Stage processing latency. - Time blocked by
backpressure. - Active/in-flight operations.

**External APIs** - Request count and error rate by provider. - Latency
p50/p95/p99. - 429/throttle count. - Retry count. - Circuit-breaker
state.

**MariaDB** - Write latency and batch size. - Rows written. -
Transaction failures/deadlocks. - Open/in-use connections. - Pool wait
count and wait duration.

**Runtime** - CPU and memory. - Goroutine count. - Worker/runtime
health. - Restarts and lease recoveries.

Use bounded-cardinality labels. Do not label metrics with job IDs,
record IDs, arbitrary URLs or other unbounded values. Put
high-cardinality detail in structured logs/traces instead.

Dashboard proposal: - Pipeline overview. - Per-stage throughput and
queue depth. - Provider health/limits. - Database persistence health. -
Failed/retried/dead-lettered executions. - Runtime resource
consumption. - Drill-down to execution detail with trace/correlation ID.

Clearly distinguish illustrative values from live measurements.

## 10. Security and operational concerns

-   Never place provider secrets or DB passwords in job payloads, logs
    or metrics.
-   Use existing GoHorizon secret/configuration conventions where
    available.
-   Ensure applications and tenants cannot publish handlers or access
    resources they are not authorized to use.
-   Validate handler names against registered handlers; never execute
    arbitrary code or dynamically load untrusted handlers.
-   Apply payload and response size limits.
-   Enforce execution deadlines and cancellation.
-   Make shutdown drain bounded and predictable.
-   Ensure lease expiry cannot allow stale workers to commit conflicting
    writes without idempotency/fencing safeguards.
-   Keep compatibility with existing Linux/systemd deployment.
-   Document resource budgets and operational failure modes.

## 11. Migration strategy

Migrate one real ingestion pipeline at a time.

1.  Select a representative Laravel workload with measurable volume and
    known output.
2.  Record baseline throughput, latency, CPU, RAM, API limits, MariaDB
    load and failure/retry behavior.
3.  Define its handler contract and idempotency behavior.
4.  Implement the Go handler and pipeline stages.
5.  Test against fixtures or a controlled API sandbox.
6.  Compare outputs with Laravel for identical input.
7.  Run load tests against the same MariaDB environment.
8.  Start with a small production traffic slice or a shadow mode that
    does not duplicate writes.
9.  Gradually increase traffic while monitoring correctness and resource
    saturation.
10. Retain the PHP implementation as a fallback until the Go path is
    proven.

Do not run both implementations against the same live data in a way that
causes duplicate side effects. Shadow mode should compare results
without committing duplicate writes, or use isolated test data.

## 12. Benchmark and acceptance criteria

A migration is successful only if it demonstrates better sustained
throughput or resource efficiency without compromising correctness or
reliability.

Capture a Laravel baseline and Go result under equivalent conditions:

-   Same input dataset and payload distribution.
-   Same API response characteristics or deterministic fixtures.
-   Same MariaDB instance/schema/indexes.
-   Same provider quotas.
-   Equivalent retry and timeout behavior.
-   Equivalent output correctness.

Measure:

  Dimension     Measurement
  ------------- ------------------------------------------------------------
  Throughput    Jobs/sec and records/sec
  Latency       End-to-end and per-stage p50/p95/p99
  CPU           Average and peak
  Memory        RSS/heap and growth over sustained run
  MariaDB       Connections, pool waits, write latency, lock/deadlock rate
  APIs          Request rate, throttling and latency
  Reliability   Failure rate, retry rate, lost/duplicated output
  Recovery      Crash recovery and abandoned-delivery recovery

Acceptance criteria to agree and quantify before implementation: - No
lost jobs under tested crash/restart scenarios. - Duplicate deliveries
do not create duplicate or inconsistent application records. - Bounded
memory under sustained downstream slowdown. - Provider quotas are
respected. - MariaDB remains within an agreed connection and load
budget. - Graceful shutdown drains or safely releases in-flight work. -
Go path produces output equivalent to the Laravel baseline. -
Throughput/resource improvement is demonstrated by repeatable benchmark
evidence. - Existing Laravel supervision and queue functionality remain
working.

Do not invent a throughput multiplier or claim success without benchmark
results.

## 13. Suggested implementation phases

### Phase 0 --- Repository audit and design validation

Before code changes: - Inspect `AGENTS.md`, `CLAUDE.md`, contribution
guidance and all relevant docs. - Inspect Git status and recent
history. - Map existing runtime/supervisor, Redis, Laravel integration,
metrics, persistence and dashboard code. - Run the existing test suite
using documented commands. - Identify existing abstractions to extend. -
Write a current-state map and gap analysis. - Propose exact
files/packages and migration sequence.

**Deliverable:** evidence-based technical design grounded in the actual
repository.

### Phase 1 --- Runtime and domain model

-   Add or refine runtime abstraction only if current architecture needs
    it.
-   Model native Go runtime alongside existing managed PHP runtime.
-   Define pipeline, handler and execution concepts.
-   Add tests proving existing PHP behavior is unchanged.

**Deliverable:** both runtime types can be represented and supervised
without regressions.

### Phase 2 --- Protocol and broker adapter

-   Finalize versioned envelope.
-   Implement dedicated Go-native queue namespace.
-   Implement claim, acknowledgement, lease/heartbeat and recovery.
-   Add Laravel producer adapter.
-   Add protocol compatibility tests and failure-injection tests.

**Deliverable:** Laravel can dispatch a neutral job that a Go handler
consumes safely.

### Phase 3 --- Bounded pipeline engine

-   Implement fetch/process/persist stages.
-   Add bounded queues and backpressure.
-   Add provider-specific concurrency/rate controls.
-   Add cancellation and graceful shutdown.
-   Test slow downstream stages and provider throttling.

**Deliverable:** a functioning native pipeline with bounded resource
use.

### Phase 4 --- MariaDB adapter and idempotency

-   Implement bounded DB pool configuration.
-   Add batch persistence primitives.
-   Add idempotent write/checkpoint patterns.
-   Test deadlocks, transient failures and
    crash-after-commit-before-ack.

**Deliverable:** safe persistence under retries and redelivery.

### Phase 5 --- Observability and tuning

-   Add stage/provider/database/runtime metrics.
-   Extend API/dashboard with pipeline views.
-   Run sustained and burst benchmarks.
-   Tune concurrency and batch settings based on evidence.

**Deliverable:** measurable, diagnosable performance.

### Phase 6 --- First workload migration

-   Select one real Laravel ingestion pipeline.
-   Port its handler and transformations.
-   Validate output equivalence.
-   Canary and gradually migrate.
-   Document rollback to PHP.

**Deliverable:** first production workload migrated with measured
results.

------------------------------------------------------------------------

## 14. Second reference workload — NestJS, Discord and Talkwalker

This workload is a second, independent architectural proving ground. It
must influence the design of the neutral protocol and pipeline engine,
but it must not cause Discord- or Talkwalker-specific business logic to
be embedded in GoHorizon core.

### 14.1 Existing application flow

The current application is described as:

```text
Discord Gateway
      |
      v
NestJS Discord listener
      |
      v
BullMQ transformation pipeline
      |
      +--> transform / filter / enrich / map
      |
      v
Batch aggregation
      |
      v
Talkwalker API batch upserts
```

Treat this as user-provided architectural context, not a verified audit
of the repository. The receiving agent must inspect the NestJS project
and its BullMQ processors before proposing a migration.

### 14.2 Recommended responsibility split

Initially retain NestJS for Discord connectivity:

- Discord Gateway connection, heartbeats, reconnects and session
  lifecycle.
- Discord library integration and event decoding.
- Guild/application-specific filtering and configuration where it is
  already implemented.
- Normalising incoming message and reaction events into the published
  GoHorizon contract.
- Publishing events/jobs to GoHorizon and handling publish failures.

Evaluate moving transformation, enrichment, batching and Talkwalker
upsert execution to Go workers. Do not assume the listener must move to
Go merely because the downstream pipeline does.

The first integration should be a Node.js/TypeScript producer SDK or a
small supported client using the documented transport protocol. The
SDK should make publishing, authentication, retries for transient
publish failures, correlation IDs and idempotency straightforward. It
must not expose broker internals as the public API.

### 14.3 Event identity, semantics and ordering

Messages, reaction additions and reaction removals are distinct event
kinds. Preserve enough source information to interpret them correctly.

The contract should support, where available:

- Discord guild, channel, message, user and emoji identifiers.
- Event kind and source event timestamp.
- Source event/delivery identifier and stable idempotency key.
- Relevant message/reaction version or state needed to distinguish
  updates and removals.
- Trace/correlation metadata and schema version.

Do not invent a universal Discord event ID if the upstream event type
does not supply one. Define deterministic idempotency keys per event
kind using stable source identifiers and document their limits.

Ordering should be configurable by partition key (for example, guild,
channel or message) where a workload requires it. Do not serialise all
traffic globally to preserve ordering. Document that ordering across
partitions is not guaranteed. A reaction removal must not be overwritten
or collapsed into a reaction addition simply because they concern the
same message or emoji.

### 14.4 Batch aggregation and external API delivery

The Talkwalker adapter belongs in an application integration or
separately versioned connector, not in generic GoHorizon core.

The pipeline engine should provide generic batch primitives:

- Maximum item count and/or encoded payload size.
- Maximum batch age / flush interval.
- Flush on graceful shutdown with a bounded deadline.
- Optional partitioning by destination, tenant or API account.
- Per-destination concurrency and rate limits.
- Retry classification for transient, throttling and permanent errors.
- Explicit handling of partial batch success/failure if the destination
  API supports or exhibits it.

Acknowledge source jobs only when the corresponding batch outcome is
known and the configured durability policy is satisfied. If a batch
contains multiple source jobs, retain the mapping from each item to its
source job/idempotency key so that partial failures can be retried without
blindly replaying successful items. If the remote API does not provide
idempotent upserts, document the residual duplicate risk; GoHorizon
cannot promise exactly-once external side effects.

Use provider-specific Retry-After/rate-limit behaviour, bounded retries,
circuit breaking where justified, and backpressure when Talkwalker is
slow or unavailable. Never let a slow destination create unbounded
in-memory batch growth.

### 14.5 Migration approach

Do not replace BullMQ in one cutover. First map the current queue names,
processors, retry/backoff settings, concurrency, job IDs, deduplication,
retention, rate limits, batch rules and failure handling. Capture output
fixtures and baseline throughput/latency/API-call counts.

Then select one transformation path for a shadow or canary migration:

1. NestJS continues receiving Discord events.
2. Publish a copy or controlled subset to GoHorizon.
3. Compare transformed output with the BullMQ implementation.
4. Validate event identity, reaction add/remove semantics and ordering
   requirements.
5. Validate batch boundaries, Talkwalker payloads and partial-failure
   recovery without double-writing production data.
6. Gradually move execution ownership, retaining a documented rollback
   path to BullMQ.

Do not run both pipelines against the same production side effect unless
there is a safe shadow mode or destination-side idempotency protection.

### 14.6 What this workload validates beyond Laravel

The Laravel and NestJS workloads together should validate that GoHorizon
is genuinely language-neutral and pipeline-capable:

- Multiple producer languages and independently versioned SDKs.
- Long-lived event listeners separated from worker execution.
- High-throughput job dispatch and bounded execution concurrency.
- Heterogeneous pipeline stages and batching.
- Partitioned ordering and event deduplication.
- Destination-specific throttling and backpressure.
- Partial batch failure and retry semantics.
- Per-application isolation and observability.

The two applications are reference workloads, not special cases to
hard-code into the core product.

------------------------------------------------------------------------

## 15. Product and licensing direction — Community Edition / Licensed Edition

The user is considering a Community Edition and a commercially licensed
Edition. This is a product strategy question, not an implementation
commitment. The receiving agent must not introduce license checks,
feature gates, commercial dependencies or edition-specific code until
the product boundary and license have been explicitly approved.

### 15.1 Recommended model: open core, one execution engine

The recommended direction is an open-core product with one shared
execution engine and a useful, production-capable Community Edition.
Do not fork the worker runtime or maintain separate Community and
Enterprise execution engines. The job protocol, delivery semantics,
worker safety, pipeline execution, retries, backpressure and core
observability should remain common.

The commercial value should come primarily from advanced fleet
operations, governance, security integrations, administration and
support — not from artificially disabling throughput or basic reliability
in Community Edition.

### 15.2 Candidate Community Edition scope

A reasonable initial Community Edition should include:

- Core GoHorizon service and native Go execution runtime.
- Existing supported Laravel worker supervision and integrations.
- Documented language-neutral job protocol.
- Community Node.js/TypeScript producer SDK or client.
- Queue and pipeline execution, bounded concurrency and backpressure.
- Retry, acknowledgement, recovery and dead-letter fundamentals.
- Basic scheduling and rate/concurrency limits.
- Basic metrics, logs, dashboard and health endpoints.
- Single-instance or modest self-hosted deployment support.
- Configuration, deployment and backup/restore documentation.
- Extension points and community contribution workflow.

Community Edition must not be a toy: an individual developer or small
team should be able to run real workloads in production, including the
basic Laravel and NestJS reference patterns, subject to documented
scale/deployment limits rather than arbitrary job-count caps.

### 15.3 Candidate Licensed Edition scope

Potential paid capabilities, subject to customer validation, include:

- Multi-node / fleet management and high-availability control plane.
- Multi-tenant or organisation-level administration and isolation.
- Advanced RBAC, SSO/SAML/OIDC integration and enterprise identity
  providers.
- Detailed audit trails, policy governance and compliance-oriented
  controls.
- Advanced autoscaling policies, placement and resource governance.
- Cross-environment management (development, staging, production) and
  centralised fleet views.
- Advanced alert routing, incident integrations and operational reports.
- Enterprise backup/restore, disaster-recovery tooling and support
  diagnostics.
- Commercial support, response-time commitments and upgrade assistance.
- Optional certified connectors or enterprise integrations where there
  is demonstrable maintenance/support cost.

This is a candidate boundary, not a final feature list. Do not put basic
job delivery safety, retries, worker recovery, core metrics or essential
security fixes behind the paywall. Avoid creating a security incentive
for Community users to remain on an unsafe version.

### 15.4 Packaging and architecture constraints

Prefer a single repository and shared core. Possible packaging options
include a community binary plus separately licensed modules or a
licensed distribution that composes the same core with additional
packages. Select the least complex approach that supports reliable
builds, transparent security updates and clear contribution boundaries.

Keep edition-specific capabilities behind explicit interfaces at the
control-plane/product boundary. Avoid scattering `if enterprise` checks
through the execution hot path. The core runtime must remain testable
without a license server or network activation. Define graceful behaviour
for expired, unavailable or invalid license services so a licensing
outage cannot silently interrupt already-running production job
execution; exact grace-period and enforcement behaviour requires product
and legal approval.

Do not add telemetry that sends customer workload data to GoHorizon
without explicit opt-in, clear documentation and a privacy review.

### 15.5 Pricing principles to investigate

For self-hosted deployments, investigate annual per-environment,
per-managed-node or per-deployment licensing, with transparent tiers.
A support subscription can be offered independently or bundled.

Avoid pricing based on every job, message, event, API call or unit of
throughput. GoHorizon is intended to increase throughput; charging a
metered tax on successful work would make adoption and capacity planning
unattractive. If hosted control-plane services are introduced later,
cloud infrastructure and service consumption may justify a separate
usage-based component, but it should be distinct from self-hosted
software licensing.

Do not invent prices or commit to a pricing metric before validating
willingness to pay with target users.

### 15.6 License selection and business validation

The user should explicitly choose the core open-source license and
commercial licensing strategy after considering contributor ownership,
third-party dependency licenses, trademark rights, distribution model
and the desired community ecosystem. Apache-2.0 is one candidate for a
permissive core; it is not a decision made by this handoff. A commercial
license for proprietary modules must be drafted and reviewed by qualified
counsel. Do not describe a source-available license as open source.

Before implementing paid features, interview prospective users and
validate which operational capabilities they would actually pay for.
The two internal reference applications prove technical relevance, not
market demand. Consider a small design-partner programme before building
an elaborate enterprise feature set.

### 15.7 Product decisions to leave open

The initial repository audit should report existing license files,
third-party license obligations, current architecture constraints and
any already-promised product commitments. It should not decide:

- The final open-source license.
- The final definition or limits of Community Edition.
- The Licensed Edition feature matrix.
- Pricing, billing or license enforcement.
- Whether commercial modules live in the same or a separate repository.

Those are explicit product-owner decisions to make after the audit and
initial customer validation.

------------------------------------------------------------------------

## 16. Instructions to the receiving coding agent

1.  **Start with repository inspection.** Do not begin by generating
    code from this document.
2.  Read all project-specific agent instructions and respect existing
    conventions.
3.  Inspect the working tree before any changes. Do not reset, clean,
    stash, checkout over, or overwrite user changes.
4.  Determine the actual current branch and remote state. Do not assume
    `main` is clean or up to date.
5.  Verify the current implementation and tests. Label each relevant
    capability as implemented, tested, documented, planned or absent.
6.  Preserve existing Laravel worker supervision and all currently
    working functionality.
7.  Prefer small, reviewable, tested increments. Do not perform a broad
    rewrite.
8.  Do not add a dependency, broker, protocol or database migration
    without explaining why it is needed and checking existing
    alternatives.
9.  Do not implement Redis Streams merely because this document mentions
    them; first evaluate the existing Redis design and compatibility
    implications.
10. Do not add arbitrary application-specific ingestion logic to
    GoHorizon core.
11. Add tests for protocol compatibility, delivery recovery,
    idempotency, backpressure, provider throttling, DB failure and
    graceful shutdown as relevant to each phase.
12. Run the repository's required tests, lint, formatting and build
    commands. Report exact commands and actual outcomes.
13. Do not claim benchmarks, tests, commits, pushes or deployments that
    have not actually happened.
14. Do not commit or push unless explicitly authorized by the user.
15. End the initial audit with:
    -   Current architecture map with exact file paths.
    -   Implemented/tested/planned/absent capability matrix.
    -   Risks and compatibility constraints.
    -   Recommended first vertical slice.
    -   Exact proposed files and tests.
    -   Questions that genuinely block implementation.

## 17. First task for the agent

**Perform Phase 0 only. Do not implement the migration yet.**

Produce a repository-grounded audit and implementation proposal. The
first vertical slice should ideally prove the end-to-end contract with
the smallest safe workload:

1.  Laravel publishes one versioned job to a dedicated GoHorizon
    transport.
2.  GoHorizon's native Go runtime claims it.
3.  A registered Go handler processes a deterministic fixture.
4.  The handler persists an idempotent result to MariaDB.
5.  The runtime acknowledges only after commit.
6.  A retry/crash test proves duplicate delivery does not duplicate the
    result.
7.  Existing Laravel worker supervision tests continue to pass.

If the current architecture makes another slice safer, explain the
reason and propose it before coding.

------------------------------------------------------------------------

**End of handoff.**
