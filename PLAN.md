# GoHorizon — plan and progress

**Updated:** 2 December 2026, `82bc18b` on `main` (the lock-loss work is on top of that; the
rehearsal record is committed with it).

This file is the working plan: what the repository does today, what the current thread is, what was
measured rather than assumed, and what is left. The reference for structure and organisation is the open-core handoff,
`docs/HANDOFF-OPEN-CORE-ARCHITECTURE.md`, with its assessment and design under
`docs/architecture/open-core-*.md`; the decisions are the ADRs under `docs/adr/`.

## Where the work stands

| Area | Status | Evidence |
|---|---|---|
| Redis/Laravel supervision | working | `internal/supervisor`, `tests/integration/e2e_test.go`, CI acceptance job |
| Lock ownership | working, alerted | `internal/redis/lock.go`, `internal/supervisor/service.go`, ADR 0004 |
| Lock-loss record | working, rehearsed | `internal/redis/loss.go`, ADR 0014 |
| Prometheus export and rules | working, rule-tested | `internal/api/prometheus.go`, `deployments/prometheus/*.yml`, `promtool test rules` in CI |
| Runbooks | current | `docs/runbook.md` |
| Native job execution plane | first handler shipped (`provider.fetch-and-store`) | `internal/jobs`, `internal/jobs/provider`, ADR 0015 |
| RabbitMQ, second runtime | not started | Phase 3 of the handoff |
| ns3086 rehearsal host | unreachable from this machine | no SSH target or DNS record found; rehearsal run locally instead |

## Current thread: a lock loss must be alertable when it lasts seconds

The instance that loses the lock stops its workers and exits, so every in-process sample is gone by
the next scrape. Three commits moved the page off that state:

- `9fa5a25` — `lock_held`, `lock.last_confirmed_at` and `lock.unconfirmed_renewals`; the unconfirmed
  alert is the one with a window to act in.
- `705c49b` / `11ca7a0` — `started_at` and `gohorizon_process_start_time_seconds`, so `changes()`
  counts restarts rather than scrapes; `GoHorizonSupervisorRestartLoop`.
- `2b63ad3` — the durable loss record in Redis (`lock.loss_count`, `lock.last_loss_at`,
  `lock.last_loss_reason`), read back at startup, with `GoHorizonSupervisorLockLost` on the age of
  the recorded instant and a one-minute hold.
- `c0bb509` / `d33a673` — the record write runs beside the drain and `Run` joins it before returning;
  `TestFenceDoesNotWaitForTheLossRecord` and `TestRunWaitsForTheLossRecordBeforeReturning` pin both
  halves, and each fails when its join is removed.
- `82bc18b` — the confirmation timestamp is published for reading (no rule reads it any more), and
  the rehearsals below are recorded in ADR 0014 and the runbook.

## Rehearsals (measured, not argued)

Setup each time: throwaway Prometheus 3.16 with the shipped rules, Alertmanager 0.28, a webhook sink
and a five-second scrape. Ports and data were temporary and are gone.

| Scenario | What the scrapes saw | What paged |
|---|---|---|
| 21 instances draining for two seconds | `lock_held=0` in 5 of 21 drains, page resolved within five seconds | held-gauge rule, best effort |
| Loss entirely between two failed scrapes | 26 samples all `lock_held=1`; `up` down for 8s | `GoHorizonSupervisorLockLost`, pending 16s later, fired at 09:37:59 |
| Fence with Redis silent, so no record can be written | `lock_held=0` from the first failed renewal (8 scrapes), `up` 0 from the first scrape after exit | `GoHorizonSupervisorLockUnconfirmed` only (6 deliveries); `GoHorizonSupervisorLockLost` never fired |
| SIGKILL at the fence, the record write cut off | log stops at the fence line; no loss metric ever held a value; `up` 0 after the kill | `GoHorizonSupervisorLockUnconfirmed` only (6 deliveries); the resumed Redis, memory intact, held no record |
| Six 2s lives phased inside a 30s scrape interval | both scrapes failed (`up` 0); no start sample; `changes()` 0 | `GoHorizonSupervisorLockLost` off the record (6 losses, 3 deliveries); `GoHorizonSupervisorRestartLoop` never appeared |

The fence-with-Redis-silent row is the documented limit: the Redis that stops confirming ownership is the same Redis that
cannot hold the record. The rehearsal confirms the coverage instead of the record — the unconfirmed
alert carries the outage, and `up` carries the exit.

## What is left

- **Re-run the two durable rehearsals against the live stack on ns3086** once its address is given;
  the numbers above came from local throwaway instances because that host does not resolve here.
- **A SIGKILL during the drain** still loses the record, now rehearsed: killed the instant the fence
  line appeared, with Redis frozen so its memory survived, the write never landed — no `could not
  record` line, no loss metric, and the resumed Redis had no loss key, so the next start reported
  `loss_count` 0. `Run` joins the write only when it returns, and a kill returns from nothing.
- **The restart count is durable.** `gohorizon_supervisor_starts_total` is incremented in Redis
  beside the loss record before the lock is attempted, so a launch that never owned the pool and a
  life no scrape saw both count; `GoHorizonSupervisorRestartLoop` now reads
  `increase(...[15m]) >= 3` instead of `changes()` over the start instant. The residual — a burst
  that begins and ends before the counter is ever scraped — is pinned in promtool and still pages
  through `GoHorizonSupervisorLockLost`.
- **A burst nobody bracketed is still uncounted.** The launch count fixed the undercount for every
  loop a scrape brackets, but six lives that both begin and end before the first sample leave the
  counter's first sample already at the total, so `increase()` has no delta. That is pinned in
  promtool and in the fixture, and `GoHorizonSupervisorLockLost` remains the page for it.
- **The rehearsals are a fixture.** `tests/rehearsal` replays all five gaps through a real
  Prometheus and Alertmanager: three at the scrape level, and the unrecordable fence and the SIGKILL
  by running the real command against a real Redis, asserting the fence log, the failed write, the
  signal, the empty record and what pages. Silence is made by a proxy that drops the supervisor's
  bytes, because a `SIGSTOP`ped Redis applies its buffered write when it resumes.
- **Next product slice:** the extended handoff's job execution plane, whose six decisions are
  [ADR 0015](docs/adr/0015-job-execution-plane.md), audited in
  [docs/architecture/phase-0-audit.md](docs/architecture/phase-0-audit.md). Increment 1a is the
  envelope, the `jobs:{pipeline}` stream key and the runner; the MariaDB sink and the Laravel
  publisher follow it, and the worker telemetry protocol is still not started. RabbitMQ remains
  Phase 3 of the original handoff.
