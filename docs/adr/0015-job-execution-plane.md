# ADR 0015 — The job execution plane: contract, transport and who owns the write

**Status:** accepted (extended handoff Phase 1; answers §7 of
`docs/architecture/phase-0-audit.md`)
**Implements:** handoff §3 (control plane and execution plane), §4 (language-neutral job
protocol), §5 (delivery semantics) and §7 (MariaDB persistence).

## Context

The extended handoff proposes a native Go execution plane and a language-neutral job
contract. The Phase 0 audit found that every gap is in that plane: `process.Spec.Launch`
renders `php artisan queue:work` argv, `internal/redis/keys.go` owns only the telemetry stream
and coordination, `internal/telemetry` reads lifecycle events rather than a job, and
`go.mod` has no MySQL driver. Six questions had to be answered before any code, because each
one changes what the first increment is.

## Decision

1. **GoHorizon may hold MariaDB credentials — scoped to one schema, one user.** The native
   runtime writes through `applications[].database` (`dsn_env`, so the password is never in the
   YAML, or `dsn_file`, a file only the service user can read, for deployments that keep secrets in files), with a dedicated user that has no DDL rights: the application's migrations still own
   the schema, and a pipeline names the table its handler may write. Rejected: routing every
   write through an application HTTP endpoint. It adds a hop and a second failure domain to
   each batch, and the endpoint would still write the row, so the ledger question below would
   be unchanged; its credential is also an application credential. The consequence is that
   GoHorizon is an execution-plane participant, which is what handoff §3 describes, and the
   blast radius is one schema rather than the server.
2. **The idempotency ledger is the application's own unique key, in the application
   database.** The handler's write is the ledger — an insert that is a no-op on an existing
   unique source key, in the same transaction as the batch. GoHorizon keeps no second ledger.
   Rejected: a ledger in GoHorizon's SQLite. It cannot commit with the business write, so a
   crash after the application commit but before the ledger write would be redelivered into a
   duplicate — the window handoff §5 names. Only the application's transaction can make the
   effect and its key atomic. GoHorizon's delivery state is the stream's own: attempts, claim
   and acknowledgement, never a record of which effects happened.
3. **The native runtime runs inside the service, as a bounded pool.** No second process and no
   second lock holder: the fence already stops the managers, and a runner that held the lock
   separately would reintroduce the two-owners state the lock exists to prevent. Rejected: a
   separate `gohorizon jobs run` daemon with its own ownership. Handoff §3.1 asks that the
   control-plane **API** stay out of the per-job path, which a goroutine pool satisfies — no
   HTTP call per job. One new config surface: `applications[].pipelines[]` (name, handlers,
   table, concurrency), started and stopped with the managers.
4. **A job stream requires Redis persistence.** The jobs runtime refuses to start unless
   `INFO persistence` reports `aof_enabled:1` and `INFO memory`'s `maxmemory_policy` is not
   `allkeys-*` or `volatile-*`, and the startup error says so. Rejected: RDB-only or
   "best effort", because a Redis restart then loses work that cannot be recreated, unlike
   telemetry events. The runbook's Redis section gains the requirement in a separate
   change: its sections are paired with alert rules by test, so it is not edited in passing.
5. **The job publisher joins `gohorizon/laravel`.** One package, one version, two
   capabilities: the telemetry API is untouched and `Jobs/JobPublisher.php` is additive.
   Rejected: a second Composer package, because two packages over one envelope drift and
   every consumer would track both versions.
6. **The native runtime is in scope for Phase 1 — additively.** PHP supervision, its tests
   and its CI job are untouched, and the runtime stays off until a pipeline is configured.
   Rejected: deferring it behind the adapter work, because the envelope, the transport and
   the claim/ack ordering are what later phases build on, and each is proved without
   touching the PHP path. The licence and edition boundary (handoff §15.7) is not a Phase 1
   input, and nothing here adds a licence check.

## Consequences

- At-least-once remains the only promise: a delivery is acknowledged after the handler's
  write returns, and a redelivery after a crash reaches the same handler, whose unique key
  makes it a no-op. The runner does not deduplicate — doing so would hide the very
  duplicate the handler must absorb.
- A payload from a protocol version this service does not read, an envelope from another
  application or pipeline, and a handler nobody registered are acknowledged and counted
  rather than retried forever: none of them can be fixed by a redelivery, and leaving them
  pending would block the pipeline behind a poison entry. Dead-lettering arrives with the
  retry policy, not before.
- `internal/redis/keys.go` gains one segment, `jobs:{pipeline}`, and its test asserts the
  full key set; `jobs:{pipeline}:handled` and `jobs:{pipeline}:discarded` keep the handled
  and discarded counts across restarts, as `coord:lock:supervisor:loss` keeps the lock
  losses, because a delivery followed by a restart before the next scrape would otherwise
  lose its count or, for a discard, never be the increase an alert reads. One script
  acknowledges and counts for both, so a crash between them loses neither and a retry
  cannot count the same entry twice. `failed` stays this run's count, because a failed
  attempt may still succeed on its redelivery, so the three counters no longer share a
  window: `jobs[]` prints each one as `{total, window}` (`lifetime` or `process`) and the
  help lines of `gohorizon_jobs_*_total` say which, so no reader takes a lifetime total
  and a per-run total for a rate. The Laravel queue keys stay the application's, and
  safety rule 1 in the README is unchanged.
- Increment 1a needs no new dependency: the envelope, the stream key, the runner and the
  handler interface are proved with a fixture stream and a fixture handler. Increment 1b adds
  `go-sql-driver/mysql` for the MariaDB write, requested separately.
