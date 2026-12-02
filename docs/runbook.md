# Runbook

One entry per alert in `deployments/prometheus/gohorizon.rules.yml`, in the order they can fire.
Each section says what the state means and what to do about it; the alert's `runbook` annotation
links to the section by its heading. `internal/api/prometheus_rules_test.go` checks that every
alert has a section here, so an alert cannot ship without its instruction.

Every capability entry is answered from the same three places, which is why the rules need no
service restart to be believed: `capabilities.error` in `GET /api/v1/health` (the reason in the
words a refused action returns), `operation_reasons` in `GET /api/v1/capabilities` (which screen is
withheld and by what fact), and the `capability-change` audit lines in the service log (when the
state changed and why it was then).

The queue entries below are answered from the same three places, for the same reason: the counts and
their age in `GET /api/v1/health` (`queues.depths`, `queues.sampled_at`, `queues.failed_samples`),
the reason in `queues.error` once an inspection has failed often enough to replace them, and the
service log (`queue depth unavailable`, `keeping the last one`), which says the same thing as it
happens.

The pool entries are answered from `lock` and `supervisors[]` in `GET /api/v1/health` (the held
state, when ownership was last confirmed and how many renewals since have not been, each
supervisor's `desired` against its `running` count, and the workers behind both), from `started_at`
for the process itself (exported as `gohorizon_process_start_time_seconds`, whose changes are the
restarts), from the workers screen, and from the service log, which names the lock loss, the exit
that crashed a worker and its next start.

The sections below are the alerts, in the order they can fire, apart from two procedures that sit
beside the states which send an operator to them: `Pressed Re-read and the descriptor is still
read-only`, after the read-only entries whose repair it confirms, and `A job went missing after a
restart without pcntl`, after that. Neither is a rule, and no alert annotation links to either: they
are what to do once an operator is already in the state, not something that pages.

## GoHorizonCapabilitiesReadOnly

**Means:** the application's capability descriptor cannot be read, so the dashboard offers no administrative action, restart included — a fact, not a stopped service.
**Do:** read `capabilities.error` for the reason, then run `php artisan gohorizon:capabilities --json` in the application: a missing or unreadable package needs `composer require gohorizon/laravel`, a schema number this service does not understand needs one side upgraded, and a failed command needs the error it printed. After repairing it, `POST /api/v1/capabilities/refresh` as an administrator re-reads the descriptor at once and answers with what it found, so the repair is confirmed without waiting out the 30-second interval or restarting the service; the `capability-refresh` audit line says who asked and whether it is readable again.

## GoHorizonCapabilitiesReadsFailing

**Means:** the re-read is running and failing — `failed_reads` has stayed at the debounce's threshold or above — so the controls are withheld because the probe does not answer, not because the application answered something this service cannot read (that state also fires `GoHorizonCapabilitiesReadOnly`, with `failed_reads` at 0). A single failed read is not this: the debounce keeps the last answer over a blip.
**Do:** read `capabilities.error` for the command's own sentence, then run `php artisan gohorizon:capabilities --json` in the application as the user the service runs it as, and fix what it prints — a package that is no longer installed, a PHP that cannot start the command, or a project path that moved. A repair is confirmed with `POST /api/v1/capabilities/refresh`; the alert clears on the first answer, which resets `failed_reads` to 0.

## GoHorizonCapabilitiesReadOnlyTooLong

**Means:** the deployment has been read-only for more than 30 minutes — the age comes from `read_only_since`, so every control has been withheld since then and nobody repaired it.
**Do:** treat it as an outage of the dashboard rather than of the queue (the workers are still supervised), and fix the descriptor as for `GoHorizonCapabilitiesReadOnly`; the age resets the moment a re-read answers, so no restart is needed to confirm the repair.

## Pressed Re-read and the descriptor is still read-only

**Means:** `POST /api/v1/capabilities/refresh` (the dashboard's `Re-read now`) ran the command just now and the application still answered something this service cannot read. The control worked — the repair did not land, or it landed somewhere the service is not looking — so the banner is the answer, not a failure of the press.
**Do:** work the reason the re-read printed back (`Still read-only: …`, the same sentence as `capabilities.error`) instead of pressing again. A missing package is `composer require gohorizon/laravel` in the application's own directory, a schema number is one side upgraded, and an artisan error is the command run by hand as the user the service runs it as. Two presses also rule the service out: every press is a `capability-refresh` audit line with its outcome and actor, and the loop's own read every 30 seconds writes `capability-change` when the state actually moves, so if neither shows an answer newer than the one you read, the service is reading a different `GOHORIZON_APPLICATION` or PHP than the shell you repaired in. A press within ten seconds of an answer, or one while a read is in flight, answers 429 with `Retry-After` and records `refused` — that is the gate, not the deployment; wait the stated seconds and press once more.

## A job went missing after a restart without pcntl

**Means:** a worker was restarted on a deployment whose PHP has no `pcntl` extension, so it could not trap SIGTERM and was stopped at once: the job it was running ceased where it stood. The dashboard said so before the press — `operation_consequences.restart_workers` is drawn beside the restart buttons — and the `worker-restart` audit line records who pressed it, the supervisor in `detail` and the worker in the request path. The job is not a failure the application knows about, which is the part that reads as data loss.
**Do:** do not go looking for it on **Failed jobs**: the application's failer writes a row when a job throws, and a killed worker never gets to throw, so there is no record, no exception and no `Retry`/`Delete` for it. That page showing nothing is the expected outcome, not a broken read, and the history will not show the attempt either — no outcome was published for it. Read the worker row instead: `Last exit` carries the kill's exit code and `Restarts` counts the recycle. The job itself was usually not deleted: it sat in the queue's reserved set and, once the connection's `retry_after` expired (published as `connections.<name>.retry_after` in `GET /api/v1/capabilities`), another worker picked it up again — so expect a second attempt, and check whether the first one's side effects already landed, because idempotency is the job's business and this service cannot stop it running twice. Two cases are worse than a duplicate: a connection the descriptor publishes as `retry_after: null` has no reservation window to expire (`sync` runs inline, `null` drops), so there is nothing to re-deliver; and a worker whose queue is not draining at all needs the pool looked at rather than the job.

## GoHorizonCapabilitiesContradiction

**Means:** the application's current answer contradicts the running configuration — a `retry_after` below a worker's `timeout`, or a `timeout` without `pcntl` — which is the launch preflight refusing a configuration that is already running.
**Do:** read `capabilities.contradiction` for the sentence a refused launch would have printed, raise `retry_after` above `timeout` (or `timeout` below it) in the application's `config/queue.php`, and restart the supervisors on your own schedule: the service publishes this contradiction and never stops healthy workers over it.

## GoHorizonCapabilitiesLoopStale

**Means:** the re-read loop got an answer at some point and has not got one for more than two intervals, so every other capability sample describes an answer that may be minutes old — a deployment that has never answered at all is read-only instead, and `GoHorizonCapabilitiesReadOnly` is the alert for it.
**Do:** check the service log for the re-read's failure (`application capabilities re-read failed`) and for whether the loop is still running at all, then confirm with `gohorizon_capabilities_last_success_timestamp_seconds` that a newer instant appears — a loop that stopped needs a service restart, a PHP command that hangs needs the application fixed.

## GoHorizonQueuesLoopStale

**Means:** the queue sampling loop got an inspection at some point and has not for more than two minutes, so the depths on the dashboard and in `queues.depths` are an old sample. Nothing is wrong with the pool: the workers are still supervised and `status` is still `ok`, which is the whole reason the sample is dated — a stopped loop used to look exactly like a quiet queue. A loop that has never answered at all is `GoHorizonQueuesSamplesFailing` instead, because `sampled_at` is 0 until the first inspection answers.
**Do:** read `queues.sampled_at` in `GET /api/v1/health` and compare it with `time()`: that is how old the counts are, and it is the same instant `gohorizon_queues_last_success_timestamp_seconds` exports. Check the service log around that instant for the last `queue depth` line — a loop that is running but whose command hangs (`gohorizon:inspect` blocking on an unreachable Redis, for example) publishes `keeping the last one` on each failed sample, and one that stopped publishes nothing at all. A loop that stopped needs a service restart; a command that hangs needs the application's connection fixed, and the alert clears with the first inspection that answers. If `queues.error` is set, the sample was replaced rather than kept and `GoHorizonQueuesSamplesFailing` is the entry for that state.

## GoHorizonQueuesSamplesFailing

**Means:** `queues.failed_samples` has stayed at the debounce's threshold or above, so two consecutive inspections did not answer and `queues.error` now stands where the counts were. One failed sample is not this: it keeps the previous counts with their original `sampled_at` and only records the streak, so a single slow artisan call does not blank the queue screen. This alert fires for a loop that never answered at all as well as for one that worked and then stopped answering, which is the case the stale alert leaves to it.
**Do:** read `queues.error` for the command's own sentence — the same words the queue screen shows — and run `php artisan gohorizon:inspect --json` in the application as the user the service runs it as, for the connections and queues the supervisors launch. A missing package needs `composer require gohorizon/laravel`, an unreachable Redis needs the application's `QUEUE_CONNECTION` and that server checked, and a payload schema number needs one side upgraded (the descriptor's `payload_schemas` and `application_payload_schemas` publish both numbers, and `operation_reasons.inspect_queues` says the same thing). A repair needs no restart: the next sample resets `failed_samples` to 0, clears `queues.error` and stamps a new `sampled_at`, and the counts come back on the next poll.

## GoHorizonQueueBacklogStale

**Means:** the oldest waiting job in a queue is more than fifteen minutes old (`oldest_pending_at` in health, exported as `gohorizon_queue_oldest_pending_age_seconds{queue=…}`), so the queue is not draining. Depth alone hides this: three jobs that have waited since this morning read as a quiet queue, which is why the age has its own alert. The count is the driver's own answer from the last inspection; a queue whose driver cannot report the instant has no sample and cannot fire this.
**Do:** compare `pending` for that queue with `gohorizon_workers{supervisor=…,state="running"}`: no running worker for the queue means the pool is not consuming it, which the workers screen and `supervisors[].workers[]` show with each worker's state and restarts. A worker that is running but crash looping is named in `crash_looping=true` and `last_exit_reason` (a memory limit or a timeout is the usual pair). If the workers are healthy and the backlog still ages, check what the jobs are waiting on — a stuck downstream call, a paused queue in the application's config, or a `retry_after` shorter than a job's run time, which shows up as `GoHorizonCapabilitiesContradiction` instead. This alert names a state, not a failure: a large imported batch legitimately fires it, and it clears when the oldest job is worked off rather than by investigating anything.

## GoHorizonSupervisorLockUnconfirmed

**Means:** two consecutive renewals could not confirm that this instance still owns the lock (`lock.unconfirmed_renewals` at 2 or more, renewed every 10 seconds), so Redis is not answering the renewal. Ownership is not disproven yet — a renewal that gets no answer is an outage, not a fence — so supervision continues and the workers keep running; but the fence stops them once the allowance (one TTL plus slack, 45 seconds) has passed without a confirmation. This is the lock alert with time to act in, and it fires first: `GoHorizonSupervisorLockLost` fires once the instance has actually stopped owning the pool, which is a few seconds of draining before it exits.
**Do:** treat it as a Redis availability incident for this instance, not a queue one — the jobs in the pool keep running meanwhile. Check the Redis the supervisors use (`lock.connection` in the log's startup lines, and the application's `QUEUE_CONNECTION`), and the log: each failed renewal writes `supervisor lock renewal failed; supervision continues, telemetry is degraded` with the Redis error. `lock.last_confirmed_at` in `GET /api/v1/health` is the last proof of ownership, and `time() - gohorizon_lock_last_confirmed_timestamp_seconds` is how much of the allowance is left. If Redis comes back before it runs out, the next renewal clears the streak and this alert with no restart; if it does not, expect `GoHorizonSupervisorLockLost` next, then the workers stopping gracefully and the process exiting — fix Redis before restarting the supervisor, or it will fail the acquisition and exit again.

## GoHorizonSupervisorLockLost

**Means:** an instance that answered a scrape and has owned the pool before (`lock.last_confirmed_at` above 0) no longer holds the lock, which is the one condition that degrades `status`: the workers it reported are being stopped and the pool belongs to another instance — or to nobody, if the owner is also down. It fires on the scrape that sees it, with no hold, because the state ends in seconds: a fenced instance drains and exits, so the log line `supervisor lock lost; stopping this instance's workers so the pool has one owner` and the exit follow within moments. A launch that never acquired the lock is not this alert (the timestamp is still 0) — that instance exits at startup with `locked by owner …` and never supervises anything.
**Do:** read `lock.last_error` in `GET /api/v1/health` for why the renewal was refused or unconfirmed, then find the owner: the surviving instance's log has `supervisor lock acquired` with its `owner` value, which is the host and pid the lock names. If no instance holds the lock, the pool is unsupervised — start one supervisor and watch `gohorizon_lock_held` return to 1; the stopped workers are not lost, and every job in flight at the stop was finished or returned to its queue under the connection's `retry_after`. If two instances are running against one application, stop the extra one: they will alternate ownership and fence each other's workers, which is the failure mode ADR 0004 exists to prevent. A scrape that arrives after the process has exited is not this alert at all; from then on the instance is Prometheus's own target-down, and the restart that follows is what raises `GoHorizonSupervisorLockUnconfirmed` again if Redis is still unreachable. A cycle of that — this alert, the exit, a fresh start, another loss — is `GoHorizonSupervisorRestartLoop`, which counts the starts because each one resets the samples read here.

## GoHorizonSupervisorRestartLoop

**Means:** this process has started three or more times in fifteen minutes (`gohorizon_process_start_time_seconds` changing; `time() - it` is the current run's uptime, and `started_at` in `GET /api/v1/health` is the same instant), so it is not a deploy or a hand restart — it is exiting on its own and being started again. The usual loop is a lost lock: the instance stops its workers through the normal graceful path, exits with `supervisor lock lost; stopping this instance's workers so the pool has one owner`, and the next launch acquires the lock, runs for seconds or minutes, and loses it again. `GoHorizonSupervisorLockLost` and `GoHorizonSupervisorLockUnconfirmed` can both stay quiet through that cycle: each describes a state that lasts seconds, and every restart puts `lock.last_confirmed_at` and `lock.unconfirmed_renewals` back in the startup window before the next scrape. This alert is the cycle itself, and the process start is the only sample that survives the restart.
**Do:** read the service log for the line each cycle ends with and the owner it names. If it is a lock loss, the causes are the ones `GoHorizonSupervisorLockLost` lists — two supervisors against one application (stop the extra one), Redis that drops or fences the renewal key, and a Redis restart under the pool — and the fix belongs to Redis or to the second instance, not to the supervisor, so fix it before the next restart: restarting into the same state is another cycle. If the exit is not a lock one, read the lines above it: a manager error, a database that is unreachable at startup, or a configuration the launch refuses all end the process rather than supervise, and each names its own cause. The alert clears by itself only when a quarter of an hour passes without three starts, so a supervisor that is crash-looping on the same error keeps it firing until the error is fixed.

## GoHorizonPoolBelowDesired

**Means:** a supervisor is running fewer workers than its `desired` count (the number the launch configuration asks for), so at least one slot is not serving its queues. The comparison is against the configuration rather than against the last count, so this is the state the release notes call a pool that is short — three workers for four slots, or none at all. A graceful recycle passes through it briefly, which the five-minute hold is for.
**Do:** read `supervisors[].running` against `desired` and the `workers[]` behind it in `GET /api/v1/health`, or the workers screen, which lists every slot with its state, restarts and last exit. A slot that is `crashed` with a rising `restarts` is `GoHorizonWorkersCrashLooping`; a slot that is `stopping` and not replaced means the manager is not restarting it, which the service log explains around the stop. If `desired` itself is lower than the configuration in the file, the running process is using a configuration that was edited on disk after launch — the file is read once at start, so a restart applies the new count. Capacity only is affected: nothing here changes `status`, and the queues keep draining with the workers that remain.

## GoHorizonWorkersCrashLooping

**Means:** `crash_looping=true` for at least one worker, which the process manager only sets after three consecutive exits that were all premature — the worker has not completed a stable run between attempts. The pool keeps replacing it, so this is not a stuck manager: it is a worker that starts well enough to be launched and then dies, losing whatever job it had picked up (and the job returns to the queue once the connection's `retry_after` expires).
**Do:** read `last_exit_code` and `last_exit_reason` for that worker — a memory limit (`Allowed memory size exhausted` with exit 255) needs the supervisor's `--memory` raised or the job made smaller, a timeout (`--timeout` reached) needs the job's own timeout or the supervisor's raised, and a missing `pcntl` shows up as a kill rather than a clean exit. The service log has one `worker is crash looping` line per streak, with the same reason and `next_start_in`. Reproduce it as the supervisor does — the same PHP, artisan path and connection — and the job's own failure will be in the application's log or in **Failed jobs** once it exhausts its attempts. A repair needs no restart of GoHorizon: the next stable run resets the streak and this clears.
