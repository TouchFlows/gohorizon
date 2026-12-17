# ADR 0021 — Balancing: pools that grow and shrink within min and max

**Status:** accepted and implemented for queue supervisors. Stream supervisors (`kind: stream`, proposed
separately) stay fixed until their demand signal (consumer-group lag) is wired in; see "Not in this decision".
**Relates to:** docs/adr/0005 (fixed allocation: one worker, one queue), docs/adr/0002 (exit classification),
docs/adr/0007 (metrics storage), handoff §8 (worker orchestration and scaling).

## Context

ADR 0005 shipped `balance.strategy: fixed` only, and made validation refuse `simple` and `auto` with an error
naming Milestone 4, so that no configuration could claim a balancing the supervisor did not do. `workers.max` had
to equal `workers.min`.

Production now needs the pool to follow the load: the TouchFlows galera queue is idle for minutes and then takes
a burst of tenant writes, and a pool sized for the burst holds idle PHP processes, while a pool sized for the
quiet hours lets the burst queue up. The handoff asks for predictable, testable policies with their decisions
recorded, and explicitly not a predictive or opaque autoscaler.

Everything the decision needs is already read:

- each queue's pending and reserved counts, sampled every 15 seconds through the adapter (ADR 0014);
- each queue's processed jobs and their total duration per minute, in the metrics store (ADR 0007), when the
  application publishes job telemetry;
- each worker's state and crash-loop status, in the manager.

## Decision

1. **Strategies.** `fixed` is unchanged. `simple` and `auto` let the pool size move between `workers.min` and
   `workers.max`. They differ only in which queue a worker serves:
   - `simple` keeps ADR 0005's round robin: slot N serves `queues[N % len(queues)]`.
   - `auto` gives a new worker to the queue with the most estimated work per worker, and takes a worker away from
     the queue with the least, without ever leaving a queue with no worker while the pool has at least one per
     queue. A running worker is never moved to another queue: allocation changes only as workers are added or
     removed, so balancing causes no restarts of its own.

   One worker still serves exactly one queue (ADR 0005). Balancing never generates a multi-queue worker.

2. **The target.** On each queue sample, for each balanced supervisor:

   ```
   work    = Σ pending(q) × runtime(q)
   needed  = ceil(work / time_to_clear)
   target  = clamp(max(needed, Σ reserved(q), 1 if any job is pending else 0), min, max)
   ```

   `runtime(q)` is the queue's average job duration over the last ten minutes of metrics history. With no
   history (telemetry off, or a queue that has not run a job yet), `balance.default_runtime_ms` stands in. The
   reserved count is a floor: those jobs are running now, and a pool smaller than them would stop busy workers.

3. **Damping, so the pool does not flap.**
   - A decision moves the pool by at most `balance.max_shift` workers.
   - After a change, the pool holds for `balance.cooldown` seconds.
   - The pool grows on the first sample that asks for it, but shrinks only when two consecutive samples ask for
     fewer workers. A burst is served at once; a single quiet sample does not undo it.
   - A pool outside its bounds (a smaller `max` after a reload, say) moves to them at once, ignoring the cooldown.

4. **Holding.** The pool keeps its size, and the reason is logged, when:
   - the queue sample failed or is incomplete (a queue without a pending count), because a decision on missing
     data is a guess;
   - any worker of the supervisor is crash looping, because more copies of a crashing worker add load and no
     throughput.

5. **Shrinking is graceful.** A removed worker gets SIGTERM, finishes the job in hand within `shutdown_grace`,
   and is SIGKILLed only after it, exactly as on shutdown. It leaves the pool at once, so the desired count is
   the new target while it drains.

6. **Recorded.** Every change is logged as `scaling decision` with the supervisor, the old and new size, and the
   reason (the work estimate, the floor or the bound that decided it). `gohorizon_supervisor_desired` reports the
   current target, so the existing pool-below-desired alert follows the pool as it moves.

7. **Configuration.**

   ```yaml
   balance:
     strategy: auto          # fixed | simple | auto
     time_to_clear: 60       # seconds the pool should need to clear its backlog; default 60
     max_shift: 1            # workers added or removed per decision; default 1
     cooldown: 30            # seconds between two changes; default 30
     default_runtime_ms: 1000  # job duration assumed without metrics history; default 1000
   workers:
     min: 2
     max: 8
   ```

   Validation: under `simple` and `auto`, `workers.min` must be at least 1 (a pool that may reach zero could never
   be adopted back after a restart, and would leave its queues unserved), `max_shift` between 1 and
   `workers.max`, `time_to_clear` and `default_runtime_ms` at least 1, and `cooldown` zero or more. Under `fixed`,
   `workers.max` must still equal `workers.min`.

## Consequences

- A burst is answered within one sample (15 seconds) plus a worker's start time, one `max_shift` at a time.
- An idle pool shrinks to `min` no faster than one `max_shift` per cooldown.
- Without job telemetry the estimate rests on `default_runtime_ms`; set it near the real job duration.
- More workers do not always mean more throughput. A queue whose jobs wait on a shared resource (the galera
  cluster's flow control is the TouchFlows case) is limited by that resource, so its `max` should stay small.
- The decision is a pure function of its inputs and is tested on its own; the manager's resize is tested with
  real processes.

## Not in this decision

- **Stream supervisors** (`kind: stream`, proposed separately). Their demand is the consumer group's lag and
  pending count, not a Laravel queue. Until that signal is read they must stay `fixed`: whichever of the two
  changes lands second makes validation refuse `simple` and `auto` for them.
- Scaling on the age of the oldest pending job, schedules, or predictions.
- A decision history API. The log and the desired gauge are the record for now.
