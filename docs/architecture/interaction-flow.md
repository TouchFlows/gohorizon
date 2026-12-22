# GoHorizon interaction flow

Reading used: how the parts of GoHorizon interact at runtime. The Laravel app and its
`gohorizon/laravel` package, Redis, the Go control plane, the PHP queue workers, SQLite
metrics, Prometheus, and the dashboard with its users. Checked against the repo at commit
`dd682b0` (HEAD of the clone made on 2026-12-22).

```mermaid
flowchart LR
    subgraph APP["Laravel 13 application"]
        HTTP["HTTP requests<br/>dispatch jobs"]
        PKG["gohorizon/laravel<br/>JobEventSubscriber, TelemetryRecorder,<br/>RedisStreamPublisher"]
        ART["artisan commands<br/>gohorizon:inspect, gohorizon:capabilities,<br/>failed:list, failed retry/forget"]
        WORKERS["php artisan queue:work<br/>(one process per worker)"]
    end

    subgraph REDIS["Redis"]
        QUEUES[("Queue lists<br/>(Laravel queue transport)")]
        EVENTS[("Telemetry stream<br/>events (XADD, MAXLEN ~)")]
        COORD[("Coordination keys<br/>supervisor lock, control, loss")]
        JOBSTREAM[("Native job streams<br/>jobs:{pipeline}, optional")]
    end

    subgraph GO["GoHorizon Go control plane (single service)"]
        SUP["Supervisor<br/>worker state machine, backoff,<br/>SIGTERM then SIGKILL"]
        LOCK["Ownership lock<br/>renewal and fencing"]
        CONS["Telemetry consumer<br/>XREADGROUP, dedupe by event id"]
        INSP["Queue inspector<br/>runs gohorizon:inspect every 15 s"]
        RUNNER["Native job runner<br/>(config-gated, goroutine pool)"]
        API["HTTP API /api/v1<br/>session, CSRF, roles, audit"]
        METRICS["/metrics<br/>Prometheus exposition"]
        STORE[("SQLite history<br/>job rows, minute/hour/day<br/>aggregates, pruned")]
        DASH["React dashboard<br/>embedded at /"]
        MARIA[("MariaDB<br/>application schema, optional<br/>native pipelines only")]
    end

    OPS["Prometheus + alert rules"]
    USER(["Person in a browser<br/>viewer / operator / administrator"])

    %% Application produces work and telemetry
    HTTP -->|"dispatch"| QUEUES
    WORKERS -->|"reserve and run"| QUEUES
    PKG -->|"1. job outcome per attempt"| EVENTS

    %% Supervisor launches and manages workers
    SUP -->|"2. spawns queue:work argv and external commands"| WORKERS
    SUP --> LOCK
    LOCK <-->|"single supervisor guarantee"| COORD
    SUP -.->|"restart / stop control"| COORD

    %% Telemetry and inspection flow back into GoHorizon
    EVENTS -->|"3. consumer group read"| CONS
    CONS -->|"history writes"| STORE
    INSP -->|"4. spawns PHP inspect command"| ART
    ART -->|"pending, reserved, delayed, oldest age"| QUEUES
    ART -->|"inspect payload"| INSP
    INSP -->|"queue depth"| SUP

    %% Native job runtime (ADR 0015, Phase 1)
    JOBSTREAM -->|"claim and ack"| RUNNER
    RUNNER -->|"idempotent write, scoped user"| MARIA

    %% Reads and operator actions
    USER -->|"sign in, load dashboard"| DASH
    DASH -->|"JSON over /api/v1"| API
    API -->|"reads history"| STORE
    API -->|"live health and workers"| SUP
    API -->|"failed retry or delete"| ART
    API -->|"restart worker"| SUP
    API -->|"native dead requeue or purge"| JOBSTREAM
    API -->|"audit record per action"| STORE

    OPS -->|"scrapes"| METRICS
    METRICS --> SUP
    METRICS --> CONS
    METRICS --> INSP
```

## Numbered interactions

1. **Telemetry out of the application.** The package records one terminal event per job attempt
   (`processed`, `released`, `failed` or `timed_out`) and XADDs it to the telemetry stream, with
   sanitised exception text.
2. **Supervision.** The supervisor spawns each `queue:work` process from its configured argv. It also starts,
   restarts and stops each configured external process (`kind: external`) from its own argv, with no shell, and
   reads the heartbeat of those that name one. It holds a Redis ownership lock with renewal and fencing so two
   services cannot supervise the same pool.
3. **Consumption.** The Go consumer reads the stream as a consumer group, deduplicates by event id,
   and writes job rows and aggregates to SQLite. Redis failures are retried without touching workers.
4. **Queue depth.** Every 15 seconds GoHorizon runs `gohorizon:inspect` in the application and reads
   pending, reserved and delayed counts plus the age of the oldest waiting job.

## Notes

- The native job runner (ADR 0015) is additive and off until a pipeline is configured. It needs Redis AOF
  persistence and writes to MariaDB through its own scoped user, not through the application's HTTP API.
- Dead letter Requeue and Purge (ADR 0017) act on the native `jobs:{pipeline}` streams. The
  Laravel failed-job actions run the application's own commands.
- RabbitMQ and other runtimes are roadmap items, so they are not drawn.
- The `cmd/cragate` CRA evidence tool is a release-time tool, not a runtime part, so it is left out.
