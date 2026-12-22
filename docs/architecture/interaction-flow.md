# GoHorizon interaction flow

Scope: how the parts of GoHorizon interact at runtime, checked against the code at `main`
(8764e11). Solid lines exist in the code today. Dashed lines and boxes marked **planned** are
not built yet and come from `docs/architecture/open-core-design.md`.

```mermaid
flowchart LR
    subgraph APP["Laravel 13 application"]
        HTTP["HTTP requests"]
        PKG["gohorizon/laravel<br/>lifecycle telemetry"]
        PUB["Job publisher<br/>pkg/jobs envelope"]
        ART["artisan commands<br/>gohorizon:inspect, capabilities,<br/>failed:list, failed retry or forget"]
        WORKERS["php artisan queue:work<br/>worker processes"]
    end

    subgraph REDIS["Redis"]
        QUEUES[("Laravel queue lists")]
        EVENTS[("Telemetry stream<br/>one entry per attempt")]
        COORD[("Coordination keys<br/>supervisor lock, control, loss")]
        SRC[("Job stream per pipeline<br/>jobs:pipeline")]
        HSTREAM[("Job stream per handler")]
    end

    subgraph GO["GoHorizon control plane (one service)"]
        SUP["Supervisor<br/>state machine, backoff, SIGTERM then SIGKILL"]
        LOCK["Ownership lock<br/>renewal and fencing"]
        CONS["Telemetry consumer<br/>dedupe by event id"]
        INSP["Queue inspector<br/>gohorizon:inspect every 15 s"]
        ROUTER["Router<br/>copies envelope to handler stream"]
        RUNNER["Native runner<br/>built-in handlers in-process:<br/>MySQL sink, Talkwalker"]
        API["HTTP API /api/v1<br/>session, CSRF, roles, audit"]
        METRICS["/metrics"]
        STORE[("SQLite history<br/>job rows and aggregates")]
        DASH["React dashboard at /"]
    end

    DB[("MariaDB or Galera<br/>application schema")]
    FETCH["External fetcher<br/>Go process, pulls from a source API"]
    EXT["External Laravel workers<br/>process envelopes and save"]
    COMM["Commercial service<br/>separate private repo"]
    OPS["Prometheus and alerts"]
    USER(["Person in a browser<br/>viewer, operator, administrator"])

    HTTP -->|"dispatch"| QUEUES
    WORKERS -->|"reserve and run"| QUEUES
    PKG -->|"1. outcome per attempt"| EVENTS
    PUB -->|"2. XADD job envelope"| SRC

    SUP -->|"3. spawns queue:work argv"| WORKERS
    SUP --- LOCK
    LOCK <-->|"single supervisor"| COORD

    EVENTS -->|"4. consumer group read"| CONS
    CONS --> STORE
    INSP -->|"5. spawns PHP inspect command"| ART
    ART -->|"pending, reserved, delayed, oldest age"| QUEUES
    ART -->|"inspect payload"| INSP
    INSP -->|"queue depth"| SUP

    SRC -->|"6. claim, route"| ROUTER
    ROUTER -->|"copy to handler stream"| HSTREAM
    HSTREAM -->|"claim and ack"| RUNNER
    RUNNER -->|"idempotent write, scoped user"| DB

    FETCH -.->|"planned: fetched work enters as envelopes, hand-off not yet specified"| SRC
    HSTREAM -.->|"planned: workers claim and ack with the job contract scripts"| EXT
    EXT -.->|"planned: save to its own target"| DB
    SUP -.->|"planned: starts and controls external workers"| EXT
    COMM -.->|"planned: HTTP API only, never Redis"| API

    USER -->|"sign in, open dashboard"| DASH
    DASH -->|"JSON over /api/v1"| API
    API --> STORE
    API -->|"status and workers"| SUP
    API -->|"restart worker"| SUP
    API -->|"failed retry or delete"| ART
    API -->|"dead letter requeue or purge"| HSTREAM
    API -->|"audit record per action"| STORE

    OPS -->|"scrapes"| METRICS
    METRICS --> SUP
    METRICS --> CONS
```

## Numbered interactions

1. **Telemetry out.** The Laravel package records one terminal event per job attempt and appends it to the telemetry stream.
2. **Jobs in.** A producer appends one envelope per job to the pipeline's job stream, with no trimming.
3. **Supervision.** The supervisor spawns each `queue:work` process and holds the ownership lock, so two services never supervise the same pool.
4. **Consumption.** The telemetry consumer reads the stream as a consumer group and writes job rows and aggregates to SQLite.
5. **Queue depth.** Every 15 seconds GoHorizon runs `gohorizon:inspect` in the application and reads pending, reserved and delayed counts.
6. **Routing and execution.** The router copies each envelope to the stream of the handler it names, and the native runner runs built-in handlers in the same process. A handler's write is its own idempotency check.

## External runners

Built today: a pipeline can be marked `external` in config, and a route copies a source
pipeline's envelopes to the external pipelines that run their handlers (`internal/config`,
`internal/jobs/route`). The Laravel `JobPublisher` in `gohorizon/laravel` writes the envelopes.

Planned, not built: a split runner. A Go process fetches from the source API, and Laravel
workers process the work and save it to the target. The workers read their handler stream with
raw Redis commands, validate each envelope, save, and acknowledge it. How the fetched work gets
into the stream is not yet specified, so that edge is a placeholder. The supervisor spawns only
`queue:work` processes today. Planned: it will start and control these workers too.

## Community and commercial split (planned)

Everything in this diagram is Community Edition (Apache-2.0). The commercial service is planned
as a separate private process. It calls the Community HTTP API over the network and never
touches Redis (open-core design, section 2, Option A).

## Notes

- Dead letters on a handler stream are listed, requeued and purged through the API (ADR 0017).
- The `cmd/cragate` release tool runs at release time and is not part of the runtime.
