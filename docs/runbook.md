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
state, when ownership was last confirmed and how many renewals since have not been, the recorded
losses — `loss_count`, `last_loss_at` and `last_loss_reason` — each supervisor's `desired` against
its `running` count, and the workers behind both), from `started_at`
for the process itself (exported as `gohorizon_process_start_time_seconds`, whose changes are the
restarts), from the workers screen, and from the service log, which names the lock loss, the exit
that crashed a worker and its next start.

The job pipeline entries are answered from `jobs[]` in `GET /api/v1/health`: each configured
pipeline's `handled` and `discarded` counts read their `total` from the records that survive a
restart (`jobs:{pipeline}:handled`, `jobs:{pipeline}:discarded`), while its `failed` count is
since this process started. Every count carries the `window` it covers — `lifetime` for the two
records, `process` for `failed` — so the three are not a rate side by side and a count that stops
moving after a restart is a lifetime one rather than a paused pipeline. The
`discarding a job this runner cannot route` line in the service log names the entry and why a
redelivery cannot fix it. `/metrics` exports the same four counts as `gohorizon_jobs_*_total`
labelled by `pipeline`, and each family's help line names its window.

The job counters are also the one entry with a check to run after a publish, because the report
and the exposition render the same numbers in two places and a build can ship one without
the other: read `jobs[]` in `GET /api/v1/health` and the `gohorizon_jobs_*_total` samples in
`/metrics`, and the backlog and read-status samples, on the running instance, then compare them pipeline by pipeline. A pass is a report
entry for every configured pipeline, each count carrying both `total` and `window` (`lifetime` for
`handled`, `discarded` and `dead_lettered`, `process` for `failed`, `current` for `dead_letter_backlog`); a
sample for that pipeline in all four counter families, a zero included; a `gohorizon_jobs_dead_letter_backlog_read_ok`
sample of 1, because a 0 is a read that failed and not an empty stream, so check Redis before rolling back; the
`gohorizon_jobs_dead_letter_backlog` sample when the report carries `dead_letter_backlog`, and none when it does
not; the report's `total` equal to the sample for the same pipeline, the backlog included; and
help lines that name their window, because a line still saying `since start` for `handled` is the
old binary showing through, as is a count with no `window`. A report with no `jobs` at all is a
deployment with no pipelines configured rather than a failed check, which is why the comparison
needs one — apart from the first seconds after a start: until the first jobs read completes, `jobs[]`
is empty and the four counter families carry their help lines but no samples, so a scrape taken then
looks like an unconfigured deployment. That window is normal and closes by itself within about ten
seconds, so wait for the next report and the next scrape, then compare. After a restart, `handled`, `discarded` and `dead_lettered` keep their totals while `failed`
returns to zero: a count that vanishes with the restart was kept in memory, and one that resets with it is
the window to report as wrong. The backlog is read again on every report, so it follows the stream and not the
restart: it can fall after an operator trims the stream, and that is not a reset.

The sections below are the alerts, in the order they can fire, apart from three procedures that sit
beside the states which send an operator to them: `Pressed Re-read and the descriptor is still
read-only`, after the read-only entries whose repair it confirms; `A job went missing after a
restart without pcntl`, after that; and `Redis cannot keep a published job`, after the pool. None is
a rule, and no alert annotation links to any: they are what to do once an operator is already in the
state, not something that pages.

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
**Do:** treat it as a Redis availability incident for this instance, not a queue one — the jobs in the pool keep running meanwhile. Check the Redis the supervisors use (`lock.connection` in the log's startup lines, and the application's `QUEUE_CONNECTION`), and the log: each failed renewal writes `supervisor lock renewal failed; supervision continues, telemetry is degraded` with the Redis error. `lock.last_confirmed_at` in `GET /api/v1/health` is the last proof of ownership, and `time() - gohorizon_lock_last_confirmed_timestamp_seconds` is how much of the allowance is left — no rule reads that timestamp any more (this streak is what pages, and the record carries the loss), so it is there for working the incident rather than for alerting. If Redis comes back before it runs out, the next renewal clears the streak and this alert with no restart; if it does not, expect `GoHorizonSupervisorLockLost` next, then the workers stopping gracefully and the process exiting — fix Redis before restarting the supervisor, or it will fail the acquisition and exit again.

## GoHorizonSupervisorLockLost

**Means:** the application has recorded an ownership loss in the last fifteen minutes (`lock.last_loss_at` and `lock.loss_count` in `GET /api/v1/health`), which is the one condition that degrades `status`: the workers the losing instance reported were stopped, and the pool belonged to another instance — or to nobody, if the owner was also down. The record is written in Redis when the fence fires and read back when the next instance starts, so it survives the restart that resets every other lock sample: `lock_held` and `lock.unconfirmed_renewals` describe only the instance that is running. This replaced a page on the held gauge, which a rehearsal measured as best-effort — with a five-second scrape and a two-second drain it caught 5 of 21 drains, and each page resolved within five seconds, because the state ended before the next scrape. The rule now reads the record rather than the gauge, and a second rehearsal pinned the case that mattered: a loss entirely between two failed scrapes — the record written as the instance exited, all 26 samples in the window still reading `lock_held=1`, `up` down for eight seconds — went pending sixteen seconds later and fired a minute after the loss, so the page no longer depends on a scrape landing in the drain. A launch that never acquired the lock records nothing — that instance exits at startup with `locked by owner …` and never supervises anything.
**Do:** read `lock.last_loss_reason` for why the lock was lost, and `lock.loss_count` to tell one loss from a loop, then find the owner: the surviving instance's log has `supervisor lock acquired` with its `owner` value, which is the host and pid the lock names. If no instance holds the lock, the pool is unsupervised — start one supervisor and watch `gohorizon_lock_held` return to 1; the stopped workers are not lost, and every job in flight at the stop was finished or returned to its queue under the connection's `retry_after`. If two instances are running against one application, stop the extra one: they will alternate ownership and fence each other's workers, which is the failure mode ADR 0004 exists to prevent. Nothing clears the record, so this alert resolves fifteen minutes after the last loss rather than when a repair lands; if the count keeps rising the loss is a loop, which `GoHorizonSupervisorRestartLoop` names. If Redis never answered the fence, the record was not written and the log says `could not record the supervisor lock loss; this exit leaves no durable trace`: that loss is visible only as the target going down and the next start. A rehearsal of exactly that — Redis killed under a running supervisor — left no `lock.last_loss_at` and no `lock.loss_count` at all, and this alert never fired nor even went pending, because it compares the record above zero and a missing record never satisfies that. `GoHorizonSupervisorLockUnconfirmed` was the page instead: firing by the third failed renewal, roughly twenty-five seconds into the outage, and the only alert the webhook sink received (six deliveries) before `up` fell to 0 on the first scrape after the exit. Treat the unconfirmed alert as the one to act on when Redis itself is the failure, because the Redis that stops the renewal is the same one that stops the loss being recorded. A SIGKILL during the drain leaves less still: the log stops at the fence line with no `could not record …` line at all, because the process never reaches the write's failure. In a rehearsal that froze Redis so its memory survived, killed the supervisor the instant the fence line appeared and then resumed Redis, the loss key did not exist and a restarted supervisor reported `loss_count` 0 with no `last_loss_at` — from the metrics and the health payload, that loss never happened. Only `up` going 0 and the unconfirmed page showed it. A loss by an unconfirmed renewal is also `GoHorizonSupervisorLockUnconfirmed` while it is still running.

## GoHorizonSupervisorRestartLoop

**Means:** this process has started three or more times in fifteen minutes (`gohorizon_process_start_time_seconds` changing; `time() - it` is the current run's uptime, and `started_at` in `GET /api/v1/health` is the same instant), so it is not a deploy or a hand restart — it is exiting on its own and being started again. The usual loop is a lost lock: the instance stops its workers through the normal graceful path, exits with `supervisor lock lost; stopping this instance's workers so the pool has one owner`, and the next launch acquires the lock, runs for seconds or minutes, and loses it again. `GoHorizonSupervisorLockUnconfirmed` can stay quiet through that cycle, because every restart puts `lock.unconfirmed_renewals` back in the startup window before the next scrape; `GoHorizonSupervisorLockLost` cannot, because it reads the record the restart does not clear — it keeps firing for fifteen minutes after each loss and pages once per cycle, however a scrape landed. That is what this alert adds: the record says a loss happened, and this says it is happening over and over. This alert is the cycle itself, and the count it reads is recorded where the loss is: the supervisor increments `starts` in its durable Redis record before it even attempts the lock, so a launch that never acquires the pool counts too, and a life shorter than the scrape interval cannot hide. It is published as `gohorizon_supervisor_starts_total` (a counter across restarts, also in `GET /api/v1/health` as `starts`) and the rule is `increase(gohorizon_supervisor_starts_total[15m]) >= 3`. That replaced counting changes in the process start instant, which saw only the restarts a scrape happened to land on: in one rehearsal 21 instances produced 20 changes across 38 failed scrapes, and six two-second lives phased inside a thirty-second interval produced none — the start series had no sample, `changes()` read 0 and this alert never appeared, while the six recorded losses had `GoHorizonSupervisorLockLost` firing and delivered three times. A counter's delta between two samples is the whole truth in between, so those same six launches now read as six once a scrape lands at all. Two cases still need the record: a burst that both begins and ends before the counter is ever scraped has its first sample already at the total, so there is no delta to fire on — that is the residual, and `lock.loss_count` is what shows the loop; and a launch that cannot reach Redis logs `could not record this supervisor start; the restart count undercounts`, which is also a launch that could not take the lock. Three starts in fifteen minutes is the threshold, so two are a deploy, a recycle or a hand restart.
**Do:** read the service log for the line each cycle ends with and the owner it names. If it is a lock loss, the causes are the ones `GoHorizonSupervisorLockLost` lists — two supervisors against one application (stop the extra one), Redis that drops or fences the renewal key, and a Redis restart under the pool — and the fix belongs to Redis or to the second instance, not to the supervisor, so fix it before the next restart: restarting into the same state is another cycle. If the exit is not a lock one, read the lines above it: a manager error, a database that is unreachable at startup, or a configuration the launch refuses all end the process rather than supervise, and each names its own cause. The alert clears by itself only when a quarter of an hour passes without three starts, so a supervisor that is crash-looping on the same error keeps it firing until the error is fixed.

## GoHorizonPoolBelowDesired

**Means:** a supervisor is running fewer workers than its `desired` count (the number the launch configuration asks for), so at least one slot is not serving its queues. The comparison is against the configuration rather than against the last count, so this is the state the release notes call a pool that is short — three workers for four slots, or none at all. A graceful recycle passes through it briefly, which the five-minute hold is for.
**Do:** read `supervisors[].running` against `desired` and the `workers[]` behind it in `GET /api/v1/health`, or the workers screen, which lists every slot with its state, restarts and last exit. A slot that is `crashed` with a rising `restarts` is `GoHorizonWorkersCrashLooping`; a slot that is `stopping` and not replaced means the manager is not restarting it, which the service log explains around the stop. If `desired` itself is lower than the configuration in the file, the running process is using a configuration that was edited on disk after launch — the file is read once at start, so a restart applies the new count. Capacity only is affected: nothing here changes `status`, and the queues keep draining with the workers that remain.

## GoHorizonWorkersCrashLooping

**Means:** `crash_looping=true` for at least one worker, which the process manager only sets after three consecutive exits that were all premature — the worker has not completed a stable run between attempts. The pool keeps replacing it, so this is not a stuck manager: it is a worker that starts well enough to be launched and then dies, losing whatever job it had picked up (and the job returns to the queue once the connection's `retry_after` expires).
**Do:** read `last_exit_code` and `last_exit_reason` for that worker — a memory limit (`Allowed memory size exhausted` with exit 255) needs the supervisor's `--memory` raised or the job made smaller, a timeout (`--timeout` reached) needs the job's own timeout or the supervisor's raised, and a missing `pcntl` shows up as a kill rather than a clean exit. The service log has one `worker is crash looping` line per streak, with the same reason and `next_start_in`. Reproduce it as the supervisor does — the same PHP, artisan path and connection — and the job's own failure will be in the application's log or in **Failed jobs** once it exhausts its attempts. A repair needs no restart of GoHorizon: the next stable run resets the streak and this clears.

## GoHorizonUnitBroken

**Means:** a systemd unit this supervisor watches (`systemd_unit`) is broken, so the workers it carries are not running. `gohorizon_unit_broken` is 1 for that unit and has been for two minutes. A unit that an operator stopped cleanly is not broken and does not fire this rule.
**Do:** read the unit's row under `units` in `GET /api/v1/health`. `broken_reason` says which break it is. `failed` means systemd's own restart policy has given up or is not set: read `journalctl -u <unit>` on the host and fix the cause, then `systemctl reset-failed` and `systemctl start`. `not-found` or `masked` means the unit is not installed or was masked: install it, or unmask it, then start it. `start failed` means GoHorizon's start did not succeed, usually a polkit refusal (a missing rule for the GoHorizon account; see `docs/operations/systemd-unit.md`): check `last_error`. `crash loop` means systemd restarted the unit three times in ten minutes after a failure: read its journal for the exit reason. `restarting often` means systemd restarted the unit `systemd_restart_limit` times (default 10) in ten minutes, whatever the result. It is often a crash with a non-zero exit code, and sometimes a clean exit under `Restart=always`: check the exit code in the journal before you change the worker, its restart policy or the limit. `unreadable` means `systemctl show` failed: check `last_error` and that `systemctl` is at `/usr/bin/systemctl`. GoHorizon never starts a failed unit itself, so clear the cause, then start the unit. The rule clears by itself once the unit is healthy.

## GoHorizonJobsDiscarding

**Means:** the job plane acknowledged at least one native delivery without handling it, so that job will not run and a redelivery will not fix it — `gohorizon_jobs_discarded_total` rose within the last fifteen minutes for at least one pipeline. A delivery is discarded only when a retry cannot change it: an entry with no `payload` field, an entry that does not decode or names another protocol version, an envelope for another application or pipeline, a payload its handler's schema refuses, or a handler this build does not register. The log line `discarding a job this runner cannot route` names the entry id and the reason. Nothing was written for it: the row the job would have produced does not exist. The acknowledgement and the count are one step, so an entry whose step failed stays pending, is logged again when it is retried, and is counted once.

**Do:** read the reason in that log line. `no handler is registered` is a configuration the deployment does not match — the pipeline lists a handler this binary does not implement, so deploy the build that registers it or correct `applications[].pipelines[].handlers` and restart; the discarded jobs are not replayed. `envelope belongs to` another application or pipeline means a producer is publishing to the wrong stream, usually a stale `GOHORIZON_APPLICATION` or pipeline name in the publisher; fix the publisher, and stop it publishing before restarting, since the entries already published are gone. A decode or `protocol_version` failure means the producer and this service disagree on the envelope: upgrade the package and the service together, as a mixed pair keeps discarding. A missing `payload` field is the producer's own bug, not a Redis one. `payload refused:` followed by a reason means the envelope routed correctly but the payload failed its handler's schema (for `provider.fetch-and-store`, `pkg/jobs/schemas/provider.fetch-and-store/v1.json`); the reason names the field. The producer is sending data its handler's contract refuses: fix the producer, because a refused job is not replayed. The count is kept in Redis and does not fall, and it survives a restart, so an instance that restarts before the next scrape still fires; it clears by itself once fifteen minutes pass without another discard. If it keeps firing, the producer is still publishing what this service cannot route.

## GoHorizonJobsDeadLettered

**Means:** a native job used every attempt its producer allowed (`max_attempts`) and was copied to the
dead-letter stream, so the service will not run it again. `gohorizon_jobs_dead_lettered_total` rose within
the last fifteen minutes for at least one pipeline. Unlike a discard, the job was routed correctly: its
handler returned an error on every attempt. Nothing has been written for it, but its payload is kept on
the stream, so the work can still be recovered (docs/adr/0016).

**Do:** read the stream first. It is `gohorizon:{application}:{environment}:jobs:{pipeline}:dead`, and
each entry carries `source_id` (the entry id it had on the jobs stream), `attempts`, `category` (what kind of
failure parked it: `timeout`, `unavailable`, `handler`, or `unrecorded` for an entry written before categories),
`reason` (the handler's last error, cut to 1024 bytes) and `payload` (the job's envelope as JSON, which can hold
customer data, so read it only as far as the decision needs). `XRANGE <key> - + COUNT 20` lists the newest ones.
The listing API and the dashboard show `category`, `attempts` and the dead-at time, never the reason or the
payload; read the reason from the stream only when the category is not enough. Find out why the handler failed
before anything else, because a requeued job that meets the same failure is dead-lettered again after the same
number of attempts. The listing is `GET /api/v1/native/{application}/{pipeline}/dead?limit=50[&before=]`, and it
needs the `native_job_list` capability, which the service withholds when it runs no native pipeline. An operator
acts on one entry at a time through the API: `POST /api/v1/native/{application}/{pipeline}/dead/{job}/requeue`
puts the stored payload back on the job stream, and `DELETE /api/v1/native/{application}/{pipeline}/dead/{job}`
removes an entry that should never run. Both need the operator
role, a CSRF token and the `native_job_requeue` or `native_job_purge` capability, and each writes an audit
line. A requeue is refused when the stored payload does not decode, and the payload is never edited. Requeue
only once a person has decided to: its attempts start again at zero, and the handler's unique key makes a
repeat of work it already committed a no-op. The dashboard's **Dead letters** screen offers both, each shown only when the descriptor reports it. The total is kept in its own Redis key (`…:jobs:{pipeline}:dead_lettered`), not read from the stream, so
trimming the stream no longer lowers it or makes Prometheus read a counter reset. Clearing the alert does not
remove the entries, and the total keeps its value. Do not trim or delete the stream to clear it anyway: the
payloads are the only copy of the work, and trimming them loses it (docs/architecture/dead-letter-retention.md).

**For a watched stream** (a pipeline listed under `streams` in `GET /api/v1/health`), GoHorizon only counts the dead
letters. The API and the **Dead letters** screen do not reach them: they answer that the service runs no such native
pipeline, which does not mean there are none. Read the entries with `XRANGE` as above, and find the cause in the
unit's journal and the application's log. Once the cause is fixed, recover an entry with the application's own tools
if it has any. Without them, a person with Redis access does by hand what a requeue does: add the entry's `payload`,
unchanged, as the only field of a new entry on the job stream, check that it was added, and only then delete that one
dead entry by its id. No audit line is written for this.

## GoHorizonJobsDeadLetterBacklog

**Means:** entries have been waiting in a pipeline's dead-letter stream for an hour or more.
`gohorizon_jobs_dead_letter_backlog` is above its threshold (100 in the shipped rules, a placeholder the product
owner has not yet set). Unlike `GoHorizonJobsDeadLettered`, which fires on each new entry, this one fires when
they are not being dealt with. If the backlog cannot be read, this alert stays silent and
`GoHorizonJobsDeadLetterBacklogUnreadable` fires instead.

**Do:** read the stream as above (`XRANGE <key> - + COUNT 20`) and find out why the entries were not handled.
Requeue and purge act on one entry each, through the API described in `GoHorizonJobsDeadLettered`; a
requeue is a manual decision, made per entry. For a watched stream those routes do not apply; follow **For a watched
stream** in that section. Trimming the stream to lower the backlog loses the payloads, so do not do it to
clear this alert.

## GoHorizonJobsDeadLetterBacklogUnreadable

**Means:** the dead-letter backlog of a native pipeline could not be read from Redis for fifteen minutes.
`gohorizon_jobs_dead_letter_backlog_read_ok` is 0 for that pipeline, so the backlog gauge is stale or absent.
This is not an empty stream: the backlog warning cannot say whether work is waiting.

**Do:** check Redis first. Is the server reachable from this instance, and does `GoHorizonJobsDeadLettered` or the
health report's `jobs[].dead_letter_backlog` field fail too? A read that times out after one second is reported
the same way, so a slow Redis looks like this as well. Once the reads succeed again the gauge returns to 1 and
the alert clears by itself. Do not act on the backlog warning until this one has cleared.

## GoHorizonRouterStopped

**Means:** the job router for a route source is not running. `gohorizon_router_running` is 0 for that
source, so envelopes on the source stream are not copied to the external pipelines that run their
handlers, and every new job waits there. The router logs `job router stopped` with the error when it
exits, and health's `routers[]` row for the source shows `running: false` and `last_error`.

**Do:** read the service log for `job router stopped` beside the source name. If the error names
Redis or the consumer group, check Redis first; the router starts again on the next service start.
If it stopped because the service is no longer the lock owner, find the instance that holds the lock
(`GoHorizonSupervisorLockLost`). If the service is running with no such line, check that the
configured route still names that source and restart after fixing it: there is no automatic restart
of a router that failed at start.

## GoHorizonRouterReadsFailing

**Means:** reads or claims from a route source failed at least twice in a row. `gohorizon_router_failed_reads`
counts the consecutive failures and is reset by the next successful read. The router logs `router read
failed` or `router claim failed` with the error and retries after one second, so the source stream is
not being consumed while this lasts. `routers[].failed_reads` and `last_error` in health show the same
state.

**Do:** check Redis reachability from this instance and read the error in the log. A `NOGROUP` or a
wrong-type error on the stream or group is a Redis state problem: the consumer group is
`gohorizon:{application}:{environment}:jobs:{source}:workers`, and the router recreates it on the next
start. A timeout or connection error points at Redis itself. The alert clears by itself when a read
succeeds; both the streak and `last_error` reset then.

## GoHorizonRouterLoopStale

**Means:** the router for a route source read successfully before but has not for more than two
minutes. `gohorizon_router_last_success_timestamp_seconds` is still the last success and the loop has
stopped making progress, even though `gohorizon_router_running` may still be 1. A router that has
never read successfully has 0 there and is reported by `GoHorizonRouterReadsFailing` instead.

**Do:** look at the log around the last successful read and at `routers[].last_error` in health. A
blocked read normally returns within the block setting (2 seconds by default); a loop stuck longer is
waiting on Redis or on a route step. Check Redis latency and whether any route source's pending count
(`gohorizon_router_pending`) keeps growing. Restarting the service is the last step, after the Redis
cause is fixed; the pending entries remain in the source group and are claimed again by the next router.

## GoHorizonRouterBacklog

**Means:** a route source has entries read and not acknowledged for five minutes or more
(`gohorizon_router_pending` > 0 for that long). The router copies each entry to its target stream
before acknowledging it, so an entry stays pending when the copy fails (`router copy failed; entry
stays pending`) or when the acknowledgement fails. A continuous high rate can also keep pending above
zero; both mean routing is falling behind the source stream.

**Do:** read the log for `router copy failed; entry stays pending` or `router acknowledge failed; the
job may be copied twice`, which names the target pipeline and job id. Check Redis and the target
stream first: a copy failure is retried when the router claims the entry again after its claim idle
(default 30 seconds). If the target pipeline has no worker reading it, the service warned at startup
(`a route target has no worker reading it`); start the worker for that pipeline, because routed jobs
wait there until it reads them. Do not delete pending entries to clear the alert.

## GoHorizonRouterPendingUnreadable

**Means:** the pending count of a route source could not be read from Redis for fifteen minutes.
`gohorizon_router_pending_read_ok` is 0 for that source, so the pending gauge is stale or absent and
`GoHorizonRouterBacklog` cannot tell whether entries are stuck.

**Do:** check Redis first, as with `GoHorizonJobsDeadLetterBacklogUnreadable`. A missing stream or
consumer group is also an error for this read, which the router creates at its start; if the source
has just been configured and the service cannot start its router, `GoHorizonRouterStopped` fires too.
Once the read succeeds again the gauge returns to 1 and the alert clears by itself.

## GoHorizonStreamBacklogStale

**Means:** the oldest job in a job stream that a watched unit consumes was published more than fifteen minutes ago
and no consumer has received it (`gohorizon_stream_oldest_age_seconds{state="unread"}`). The unit is stopped, or it
runs and cannot keep up.

**Do:** read the stream's row under `streams` in `GET /api/v1/health`; `supervisors` names the units that consume it.
Check each unit's row under `units` and its journal (`journalctl -u <unit>`). A unit that is stopped has to be started. A
running unit with `pending` above zero is busy: look for a slow handler or a burst. A running unit with `pending` at
zero is not reading: check that it uses the same Redis, application and environment. Do not trim the stream to clear
the alert, because its unread entries are jobs that have not run.

## GoHorizonStreamJobStuck

**Means:** a job was published more than thirty minutes ago, a consumer received it, and it is still not acknowledged
(`gohorizon_stream_oldest_age_seconds{state="pending"}`). A failing job is normally dead-lettered before this age.

**Do:** read the unit's journal and the application's log for the handler's error. A handler that is still running holds
the entry until it returns. An entry left by a consumer that died is claimed again after the consumer's claim idle
(five minutes by default). A producer that sets no `max_attempts` never dead-letters, so its failing job stays here
until the cause is fixed. The age counts from publication, so a job that waited unread for long can reach this alert
soon after it was received.

## GoHorizonStreamUnreadable

**Means:** GoHorizon has not measured a watched job stream for minutes, so `GoHorizonStreamBacklogStale` and
`GoHorizonStreamJobStuck` cannot see it, and its dead letters are not counted. It does not mean the stream is empty.

**Do:** read `error` on the stream's row in health. `the job stream does not exist` means nothing was ever published, or
`stream` in the configuration does not match the pipeline's name, application or environment. `no workers consumer group`
means no worker has ever read the stream: check the unit. Any other error is Redis: check it as for
`GoHorizonJobsDeadLetterBacklogUnreadable`. With no `error`, the measuring loop itself has stopped, so read GoHorizon's log.

## Redis cannot keep a published job

**Means:** `applications[].pipelines[]` is configured, so this service executes native jobs, and it
refused to start because of the server in front of it: `INFO persistence` reports `aof_enabled:0`, or
`INFO memory`'s `maxmemory_policy` is `allkeys-*` or `volatile-*`. A published job is work that has
not run, and nothing recreates it, so a Redis restart or an eviction would lose it; the refusal is
the guard, and its message names which of the two facts failed (docs/adr/0015 item 4).
**Do:** turn AOF on (`appendonly yes`, then `CONFIG REWRITE`, and let the rewrite finish —
`aof_rewrite_in_progress` back to 0 — before starting the service), and set `maxmemory-policy
noeviction`. Start the service afterwards; it starts once both report as required. Telemetry events
are unaffected, because an observation can be trimmed, so a deployment with no pipelines configured
never sees this refusal.
