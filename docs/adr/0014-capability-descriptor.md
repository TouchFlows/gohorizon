# ADR 0014 — Publishing the application's capabilities, and gating on them

**Status:** accepted (universal-platform slice 1, continuing docs/adr/0001 and
docs/adr/0011)
**Implements:** handoff §5.3 (capability negotiation) and §11 ("the UI must use capability
information from the API to hide or disable unsupported operations").

## Context

GoHorizon already asks the application what it supports: `internal/adapter` runs
`php artisan gohorizon:capabilities --json` before any worker starts, and refuses a launch the
payload contradicts (a `--timeout` without pcntl, or one at or above the connection's
`retry_after`). That answer is a subset of what the package reports — the connections, the
runtime, the telemetry stream and the lifecycle events — and until now it lived only inside the
startup preflight.

Meanwhile the dashboard decides what it may offer from the session alone: a deployment with
users draws `Restart`, `Retry` and `Delete`, and a deployment without users draws none. That was
correct while Laravel/Redis was the only integration. It stops being correct the moment a
deployment's application does not answer the probe, or reports a schema this service does not
know: the screen would offer actions whose commands cannot run, and the only thing between the
operator and a refusal would be the 503 the action returns.

## Decision

1. **`GET /api/v1/capabilities` publishes the descriptor read at startup.** It is a read in the
   session-gated group, so any signed-in role may ask, and it is read-only: a POST is a 405. It
   answers `Cache-Control: no-store`, like every other operational read.
2. **The descriptor is a snapshot the service refreshes, never a probe on a read path.**
   The endpoint reads the last answer from memory, so a dashboard load costs no process and
   cannot block on PHP. A re-read is asked for explicitly — by the loop, or by an administrator
   who has just repaired the deployment (see below). `supervisor.New` publishes the preflight's own answer first, and
   `probeLoop` then re-reads it every 30 seconds, so a deployment repaired, upgraded or broken
   while the service runs is presented as it is now without a restart. The refresh only
   publishes: the launch preflight is a decision about workers that are already running, so a
   contradiction found later is reported, never enforced — a queue configuration that changes
   under a live pool still needs the restart it always needed.
3. **The response separates "what the application said" from "what this service can do".**
   `available` is true only when the probe answered with a schema this service understands;
   `error` otherwise says which (the probe's own wording, or the two schema numbers). The
   descriptor fields (`schema`, `package`, `package_version`, `laravel`, `php`, `application`,
   `environment`, `default_connection`, `connections`, `pcntl`, `telemetry_stream`, `events`) are
   published unchanged when it is true and omitted when it is not: a field this service thinks
   it recognises is not meaningful in another schema. `retry_after` is null for a driver with no
   reservation window, never an invented zero. The document also dates itself and repeats the
   launch's objection: `last_read_at` is when the loop last got an answer and `contradiction` is
   what that answer contradicts in the running configuration, in the words the preflight refuses
   with. Both describe the read rather than the application, so they are published whether or not
   the descriptor could be read, and they are the two values health already publishes — a client
   that only polls the descriptor is told the same age and the same sentence as a monitor.
4. **`operations` is derived from what the descriptor says, and `operation_reasons` says why a
   withheld entry is withheld.** A descriptor that cannot be read is read-only as a whole:
   every entry false, restart included, because a deployment whose descriptor could not be read
   is presented as read-only until it is repaired, so the dashboard never offers an action
   beside an unexplained failure. The supervisor can still restart a process it owns — the
   operator just is not offered that control from a page that cannot say what the deployment
   is. A descriptor that *can* be read is still not a promise that every screen has something
   to show, so two entries follow the facts the payload carries: `telemetry` follows
   `telemetry.stream` (no stream, no events to show), and `inspect_queues` follows both the
   inspect payload version the application reports (decision 7) and the connections' drivers
   (`sync` runs a job inline and `null` drops it, so neither has a queue, a backlog or a depth;
   an unknown driver is assumed inspectable, because the inspect payload omits a count its
   driver cannot answer instead of inventing one). `failed_jobs_list` follows the failed-list
   version the application reports; `failed_job_retry` and `failed_job_delete` follow
   `available`, because they run Laravel's own commands rather than that payload.
   `restart_workers` follows `available` alone, because restarting is the supervisor's own
   action. It is offered even where pcntl is missing, and that is the one case where the document
   publishes a consequence instead of withholding the operation: without the extension a restart
   is not the graceful stop it is elsewhere — SIGTERM, then SIGKILL only after the grace period
   (docs/adr/0002) — but an immediate kill, and the same deployment has no enforceable worker
   timeout, so that kill is the only recovery a wedged worker has. `operation_consequences` says
   so for `restart_workers` (the job it is running is lost, and pcntl is what would let it
   finish), and both the control and the route stay available: removing the only way to reach the
   pool would strand an operator whose worker is stuck. A consequence is published only where one
   exists, so a deployment that can trap the signal carries no entry at all. Every withheld entry carries its reason in the service's words, so a control that
   disappears says why instead of only disappearing. The same derivation gates the reads:
   `/api/v1/metrics`, `/api/v1/jobs` and `/api/v1/jobs/{id}` follow `telemetry` — a deployment
   that reports no telemetry stream has no history to page through — and `/api/v1/failed` follows
   `failed_jobs_list`, so a read whose operation the application's own answer withholds is
   refused with the published reason (503) instead of running the command and serving an empty
   page. The gate follows the reported fact rather than the read-only state: a descriptor that
   could not be read says nothing about these commands, so they are still served, which keeps
   the failed list — the operator's only view of what the application stored — readable on a
   deployment that is missing only its capabilities command (decision 7). Nothing is recorded:
   a read repeats on every poll, and an audit line per poll would describe a page rather than an
   action.
5. **An unavailable or unreadable adapter is a 200, not a 503.** "This deployment cannot do
   that" is the answer the caller asked for; a 503 would describe a failed read and invite a
   retry of a fact that does not change until the service restarts.
6. **The dashboard gates its controls on the descriptor.** The failed screen offers `Retry` and
   `Delete` per `failed_job_retry` / `failed_job_delete` and the worker rows offer `Restart` per
   `restart_workers`; a control that is not advertised is disabled (or, when neither failed-job
   action is offered, replaced by the reason), and the reason is the descriptor's `error` in the
   service's own words, so a missing control explains itself instead of only disappearing. The
   session still decides first: without users there are no administrative routes at all
   (docs/adr/0011). A descriptor read that has not answered — still in flight, or a transient
   failure — leaves the controls as the session alone decides, because a blip must not hide a
   control the service still offers, and the service refuses what it cannot do. The dashboard
   refreshes the descriptor on the health poll's interval instead of reading it once at mount,
   so a deployment repaired and restarted gets its controls back without a page reload; a
   refresh that fails keeps the last descriptor, since falling back would put back a control
   the service would refuse.
7. **Both sides of the payload contract are published, and a mismatch withholds only the
   affected operation.** `gohorizon:capabilities` reports the versions its own inspect and
   failed-list commands print, taken from the constants those commands print so the two cannot
   drift apart. The descriptor publishes the versions this service reads in `payload_schemas` —
   they describe this service, so they are published even when the descriptor is unavailable —
   and what the application reported in `application_payload_schemas`, so a client sees two
   numbers rather than only a sentence. When the application reports a version this service does
   not read, only the operation that would misread that payload is withheld (`inspect_queues` or
   `failed_jobs_list`), with both numbers in its reason; everything else keeps working, because
   a package that changed one payload is not a deployment that cannot describe itself. A package
   older than the field reports nothing, which is treated as compatible: refusing a package for
   a claim it never made would read as a deployment fault. The service also stops making the
   read it knows it cannot use: the queue loop does not start `gohorizon:inspect` while the
   reported inspect payload is one this service does not read, and `GET /api/v1/failed` answers
   503 with that reason instead of running the command — a mismatch is not worth a PHP process
   per interval or per request. A descriptor that could not be read is *not* treated this way:
   it says nothing about the other commands, which may still answer (a package whose only
   broken command is `gohorizon:capabilities` still has a readable queue). The decoders still
   refuse a payload declaring another version at read time, so the check holds for a caller that
   never asks the descriptor — and the acceptance tests compare both published numbers with what
   the fixture's own commands print, so a package bump cannot pass unnoticed.

## Consequences

- The screen and the service now agree about what exists: a deployment whose application cannot
  answer offers no failed-job actions and says why, and an operator installing or repairing the
  package sees the same message in the dashboard as in the service log.
- `restart_workers` follows `available` rather than standing alone. The supervisor losing a
  capability of its own would be wrong — it still owns the pool — but the dashboard's reading of
  an unavailable descriptor is "this deployment is read-only, and here is what to repair", which
  is only coherent if every control obeys it. The descriptor, not the screen, still decides,
  which is the seam a later external-worker integration needs. A readable descriptor withholds
  nothing here, even without pcntl: an offered action that costs more than its name says is a
  sentence beside the control (`operation_consequences`), not a withdrawal, because a deployment
  that cannot trap SIGTERM also cannot bound a job, and there the blunt stop is the recovery.
  A consequence leaves no failed record — the failer writes a row only when a job throws, and a
  killed worker never gets to — so the runbook carries the procedure for it: what will not be on
  `Failed jobs`, what the worker row and the `worker-restart` line do say, and why the job is
  usually re-delivered once `retry_after` expires rather than lost.
- A withheld payload is also a read the service skips. `sampleQueues` publishes the reason as
  `queues.error` (and logs it once per change) instead of starting PHP to fail decoding on every
  tick, and `failedJobList` answers 503 with the reason before asking the application. Both
  resume on the next tick or request after a repair, so the skip is the current answer rather
  than a latch; neither changes the report's status, because the pool is still supervised.
- A descriptor transition is recorded in the audit log. When the deployment becomes read-only
  (with the reason), becomes readable again, or the package changes under a readable descriptor,
  the service writes a `capability-change` record with the outcome `changed` and no user: nobody
  acted, and the line exists for the question asked after the fact. A reason that varies while
  the deployment stays read-only stays in the log, so the trail is transitions rather than one
  line per interval. The same transition stamps `read_only_since` in health, and the launch
  probe stamps it when the service starts against a deployment it cannot read, recording
  `started read-only: …` before Redis is even opened. A restart into the read-only state is
  therefore a record with an age rather than only a warning, and "how long has this been
  read-only" is arithmetic on a field instead of a search of the log. The descriptor publishes
  the same instant as `read_only_since`, so the dashboard's banner says how long the controls
  have been withheld from the payload it already gates them on, without a second poll to health
  for one number.
- The reads are gated by the same rule, one fact at a time. `/api/v1/metrics`, `/api/v1/jobs`
  and `/api/v1/jobs/{id}` answer 503 with the `telemetry` reason when the application reports no
  stream, and `/api/v1/failed` answers 503 with the `failed_jobs_list` reason when its payload is
  a version this service does not read, in both cases before the store or the command is touched.
  A caller that never reads the descriptor therefore cannot be handed a page the deployment
  cannot fill, and a caller that does read it is told the same sentence twice. The gate is not
  the read-only state: a descriptor that could not be read is not a report about the failed
  store or the history, so those reads are still served, and the read-only deployment the
  controls are withheld from is still the one an operator can inspect while repairing it. The
  refusal is not audited, unlike an action's, because a dashboard poll would write a line every
  five seconds about nobody in particular; the refusal is in the response and in the reason the
  descriptor publishes.
- The refusal is the service's, not only the page's. `requireCapability` derives the same
  operations the descriptor publishes and answers 503 with the withheld entry's own reason (the
  descriptor's `error` when the whole descriptor could not be read) for
  `POST /api/v1/workers/{worker}/restart`,
  `POST /api/v1/failed/{job}/retry` and `DELETE /api/v1/failed/{job}` whenever the descriptor is
  unavailable, records the refusal under that action's audit entry, and runs after the role and
  token checks — so a caller refused for its role is told that, not that the deployment is
  read-only. Nothing is asked of the pool or the application first: the refusal is not an action
  that happened and was then explained.
- A repaired deployment recovers on its own, without a restart. `probeLoop` re-reads the
  descriptor on an interval, so installing the package — or removing it — changes what the
  endpoint publishes within one interval, and the dashboard's refresh draws the controls, or the
  reason, that follow. The re-read is cheap but not free: it starts PHP once per interval per
  application, which is why the interval is slow and why the HTTP read path still starts nothing.
- A repair can be confirmed on demand. `POST /api/v1/capabilities/refresh` re-reads the
  descriptor now and answers with the document a GET would, so whoever has just installed the
  package or raised `retry_after` reads the result instead of waiting out the interval — or
  restarting the service, which would stop the pool to answer a question. It needs the
  administrator role and the token, because it starts a PHP command on the application's host,
  and it is recorded under `capability-refresh` with what the read found (`readable: schema 1,
  package gohorizon/laravel 0.1.0`, or `still read-only: …`), so "did the repair work, and who
  checked" is answerable afterwards. It is deliberately not gated on the descriptor: the
  deployment presented as read-only is exactly the one worth re-reading. The answer is published
  as it was read, without the debounce a scheduled read gets, because the caller is waiting on
  this read and keeping the last answer would tell them nothing — and it is still only
  published, so a contradiction found here is reported and never enforced. Reads are serialized,
  so the loop and the operator cannot publish each other's answer out of order, and a manual
  read counts as the loop's last answer because it is one: it updates
  `gohorizon_capabilities_last_success_timestamp_seconds` when it gets an answer. It is also
  single-flight with a short cooldown: a press that arrives while a read is running is answered
  429 without starting a command, and one that arrives within ten seconds of the last answer is
  answered 429 with `Retry-After`, so repeated presses cannot stack PHP runs behind the loop's own
  read or turn the control into a poll that competes with the interval. Both refusals are recorded
  under `capability-refresh`, because the caller asked and nothing ran. The dashboard
  draws it as `Re-read now` beside the read-only banner, for the administrator role only,
  disabled while the request is in flight, and says what the read found (`Readable: schema 1,
  package gohorizon/laravel 0.1.0`, `Still read-only: …`, or the service's refusal). That answer
  outlives the banner: a successful read is what takes the banner away, so the notice is mounted
  whether or not one is drawn, and the outcome stays on screen after the controls come back
  instead of unmounting at the moment it became the answer. The banner keeps its own line: the
  button is a sibling, so the sentence the alerting language is matched on is not decorated.
- The state is alertable without the log. `GET /api/v1/health` carries a `capabilities` object
  (`available`, `schema`, `failed_reads`, `error`, `contradiction`, `last_read_at`,
  `read_only_since`) and `/metrics`
  carries `gohorizon_capabilities_available`, `gohorizon_capabilities_failed_reads` and
  `gohorizon_capabilities_contradiction`, all gauges. A fourth sample,
  `gohorizon_capabilities_last_success_timestamp_seconds`, is when the loop last got an answer:
  every other value here describes the last answer, so a re-read loop that stopped would publish
  a healthy descriptor forever, failed streak of zero and all. It is a timestamp rather than an
  age, so the alert is `time() - it > 3 * interval`, the launch read counts as the first answer,
  and an answer this service cannot read still counts as a read — that failure is `available`'s
  to report. A fifth sample,
  `gohorizon_capabilities_read_only_since_timestamp_seconds`, is the instant the deployment went
  read-only: zero while it is readable, stamped by the transition and cleared by the repair, so a
  rule can fire on how long a state has lasted rather than on a fact that was already true. The
  report status is not degraded by either: this service still supervises a pool it cannot
  describe, and a health check that restarted it over that would take healthy workers down
  (docs/adr/0004 item 7). The failed-read streak is published so a run of failures is visible
  rather than only its consequence: one failed read is the blip the debounce exists for, so the
  shipped rule holds at the threshold itself and says the controls are withheld because the probe
  does not answer, which the read-only alert cannot distinguish from an answer this service
  cannot read (there `failed_reads` is 0). The reason is the same sentence the endpoint and a
  refused action publish.
- The queue sample is alertable on the same terms, because it has the same failure shape. Health
  publishes `queues.sampled_at` (when the depths were read) and `queues.failed_samples` (the
  streak behind whatever it publishes), so `/metrics` carries
  `gohorizon_queues_last_success_timestamp_seconds` and `gohorizon_queues_failed_samples` beside
  `gohorizon_queue_jobs`, plus `gohorizon_queue_oldest_pending_age_seconds{queue=…}` computed
  from `oldest_pending_at` at scrape time. The age sample is there because depth says how much
  work is waiting and not how long it has waited: three jobs can be stalled for a day, and the
  unix instant health publishes is not something a rule can compare without arithmetic of its
  own. A queue whose driver could not report the instant has no age sample, an instant from this
  host's future is written as zero rather than as a negative age, and a loop that has not sampled
  yet writes `0` rather than omitting the timestamp — the guard the capability rules already use.
- The rules ship with the metrics. `deployments/prometheus/gohorizon.rules.yml` holds one rule
  per state this section describes — read-only, read-only because the probe keeps failing (from
  `failed_reads`), read-only for more than thirty minutes (from `read_only_since`), the
  contradiction, a stale re-read loop, and for the queue sample a stale loop, a confirmed run of
  failed inspections and a backlog older than fifteen minutes — and each alert names a section of
  `docs/runbook.md` that says what the state means and what to do. A test renders a scrape and
  checks every metric an expression names against the families the exporter writes, and checks
  every alert against its runbook section: a renamed sample or a retired alert fails the build
  instead of leaving a rule that never fires or an instruction nobody can find.   The rules carry
  `promtool test rules` cases of their own, which is where the guards are pinned rather than only
  argued: a loop that never answered (`last_success` 0) must not fire the stale alert, the
  read-only age must ignore the zero it writes while the deployment is readable, one failed queue
  inspection must not fire the failing alert while two do, and a backlog sitting exactly on the
  fifteen-minute threshold must not page anyone. CI runs
  `promtool check rules` and `promtool test rules` on the shipped files, so a syntax error and a
  guard that stopped guarding both fail the build.
- The pool's own states page too, because the report already carries them and the worst one had no
  rule. `/metrics` now writes `gohorizon_supervisor_desired{supervisor=…}` beside the worker
  gauge: the state counts only exist for states somebody is in, so a pool of none has no sample at
  all and no comparison can see it — the desired number is what makes "one short" a question, and
  the shortfall expression folds a zero series in beside the sum so an empty pool is a shortfall
  rather than an absent metric. The shortfall holds for five minutes so a graceful recycle and its
  replacement pass, and `gohorizon_crash_looping_workers > 0` — a worker the manager already
  declared looping after three premature exits — for ten, so a worker that recovers on its fourth
  attempt never pages anyone.
- The lock loss needed a record that outlives the process, not a hold, which is the second reason
  this section changed. `gohorizon_lock_held == 0` was a page that could only fire when a scrape
  landed inside the drain: a fenced instance stops its workers through the normal graceful path and
  exits, so the state lasts seconds and a hold — the floor the rule tests keep for every other
  alert — would have outlived it. Publishing the confirmation timestamp did not fix that, because
  the next launch resets it, and a rehearsal measured the page as best-effort: with a five-second
  scrape and a two-second drain, `GoHorizonSupervisorLockLost` caught 5 of 21 drains and each page
  resolved within five seconds. The loss is therefore recorded where the restart cannot reset it:
  `lock.loss_count`, `lock.last_loss_at` and `lock.last_loss_reason`
  (`gohorizon_lock_losses_total`, `gohorizon_lock_last_loss_timestamp_seconds`) are written to Redis
  at the fence and read back at startup, so a single loss is still published after the instance that
  suffered it has gone. The write is started at the fence, runs beside the drain and is joined before
  the process returns, so a Redis silence that makes it retry does not delay the workers' stop: the
  drain waits for the workers, never for the record. The rule reads the record's age — `time() - last_loss_at < 15m` — so it can
  carry a one-minute hold, which is why only one of the two lock rules is still allowed to have
  none. A second rehearsal against the same throwaway Prometheus 3.16 and Alertmanager 0.28, with a
  five-second scrape, put a loss entirely between two failed scrapes: the instance lost the lock at
  09:36:43 and the record was written as it exited, so no scrape ever served `lock_held=0` — all 26
  samples in the window read 1, and `count_over_time(lock_held[5m])` equaled `sum_over_time(up[5m])`,
  which is the held-gauge rule staying quiet. `up` failed for eight seconds across that gap, and the
  durable rule still went pending at 09:36:59 and fired at 09:37:59 — a minute after the loss, not a
  minute after a scrape saw it — with one webhook delivery of the critical
  `GoHorizonSupervisorLockLost` and `lock_losses_total` at 1 on the next readable scrape. That is
  the case the record exists for: a loss no scrape ever saw still paged, off the instant the fence
  wrote.
  `lock.last_confirmed_at` and `lock.unconfirmed_renewals` remain the in-process state they
  were: the age of the last proof and the streak of renewals since. The streak is the alert with a
  window to act in — two renewals, twenty seconds, roughly half the fence allowance — and the only
  lock rule that carries no hold; the timestamp is published for reading rather than for firing, as
  no shipped rule reads it now that the loss rule reads the record. A restart resets it, so it dates
  this run only, but it is the instant an operator subtracts from now to see how much of the fence
  allowance is left. The record has one limit: Redis that never answered the fence cannot
  be written, so that loss is visible only as the target going down and as the restart loop, and the
  log names it. A rehearsal measured that limit instead of arguing it, with the real binary, a
  dedicated Redis, Prometheus 3.16 on a five-second scrape and the shipped rules: killing Redis at
  the source of the renewal produced four failed renewals over forty seconds, a fence at 12:17:37
  (`renewal has not confirmed ownership for 50s`), three failed record attempts logged at 12:17:39
  as `could not record the supervisor lock loss; this exit leaves no durable trace`, and an exit a
  second later. Neither `gohorizon_lock_last_loss_timestamp_seconds` nor
  `gohorizon_lock_losses_total` ever held a value, and `GoHorizonSupervisorLockLost` never fired — its
  expression compares above zero, which a missing record never satisfies, so this alert cannot be the
  one that covers this case. Nothing was silent anyway: `gohorizon_lock_held` read 0 from the first
  failed renewal (eight scrapes before the exit), `GoHorizonSupervisorLockUnconfirmed` was firing by
  the third, and `up` went 0 on the first scrape after the exit; the webhook sink received six
  deliveries, every one of them the unconfirmed alert. The unrecorded loss is covered by the alert
  that precedes the fence and by the target going down — which is what the runbook tells an operator
  to read — and never by the loss rule.
  The join has a limit of its own, and it was rehearsed the same way: it runs only when `Run` returns,
  and a SIGKILL returns from nothing. Freezing the rehearsal's Redis (`SIGSTOP`, so its memory would
  survive), the fence fired at T0+47 and the process was killed the instant its line appeared; `wait`
  reported 137. The log stopped at the fence line, with no `could not record the supervisor lock loss`
  line and no `telemetry consumer stopped` line either — the drain had not finished, so the log does
  not even say the record is missing. Prometheus never saw a loss sample, `GoHorizonSupervisorLockLost`
  never fired, and `GoHorizonSupervisorLockUnconfirmed` was again the only page (six deliveries) before
  `up` went 0 on the first scrape after the kill. Redis resumed with its memory intact — the marker key
  written before the freeze still read `alive` and PING answered — and
  `gohorizon:rehearsal:rehearsal:coord:lock:supervisor:loss` did not exist; a supervisor started
  against it published `lock.loss_count` 0, `gohorizon_lock_last_loss_timestamp_seconds` 0, and a
  health `lock` object with no `last_loss_at` at all, so the next instance began as though the pool had
  never been lost. This one cannot be closed by waiting longer in `Run`: a kill runs no join, no defer
  and no log line. It is why the loss rule is paired with the target going down and with the restart
  count rather than standing alone.
- A restart resets the lock, so the cycle needed a sample of its own. Every in-process lock sample
  above is over in seconds and every launch puts it back in the startup window, so an instance that
  loses ownership, drains, exits and is started again repeated for hours with both lock rules quiet
  — unless a scrape happened to land inside the drain, which is luck rather than monitoring. The
  recorded loss closed half of that; this is what says the cycle is repeating.
  `started_at` (`gohorizon_process_start_time_seconds`) is the process's own start, and its age is
  the current run's uptime; the restart count is no longer read from it. `changes()` over a start
  instant counts only the changes a scrape saw, and rehearsals measured both ways that misses: the
  earlier twenty-one instances produced twenty changes across thirty-eight failed scrapes, and six
  two-second lives phased inside a thirty-second scrape interval produced none — both scrapes in
  that window failed, the series had no sample at all, `changes()` read 0 and
  `GoHorizonSupervisorRestartLoop` never appeared, while the six losses those lives recorded had
  `GoHorizonSupervisorLockLost` firing and delivered three times.
  So the launch count is recorded where the loss is: the same durable hash carries `starts`,
  incremented by `Run` before the lock is attempted, so a launch that never owns the pool counts too.
  It is published as `gohorizon_supervisor_starts_total` and the rule reads
  `increase(gohorizon_supervisor_starts_total[15m]) >= 3`. A counter's delta between any two samples
  is the whole truth in between: the five launches that collapsed into one change now read as five,
  and a burst no scrape landed in still shows as a jump once a scrape lands on either side of it.
  Three starts in fifteen minutes is a loop rather than a deploy or a hand restart, and the
  five-minute hold lets a burst that stopped resolve. Promtool cases pin a launch every minute
  firing, a jump of five between two scrapes firing, a flat total quiet however high it is, two
  starts quiet, and one launch quiet.
  What the counter cannot see is a burst that both begins and ends before it is ever scraped: the
  first sample is already the total, so there is no delta. That residual is pinned as a promtool
  case, and it is why the loss record remains the page for a loop nobody observed — the record keeps
  `GoHorizonSupervisorLockLost` firing for fifteen minutes after each loss. The count is also only
  as good as its write: a launch that cannot reach Redis logs `could not record this supervisor
  start; the restart count undercounts` and supervises anyway, because Redis that cannot answer
  refuses the lock a moment later.
  All five outcomes this section quotes are cases in the repo-owned fixture at `tests/rehearsal`,
  behind the `rehearsal` build tag, which replays them against these rules through a real Prometheus
  and Alertmanager: six lives no scrape saw, five launches between two scrapes, a loss over before the
  next scrape, an unrecordable fence, and a SIGKILL at the fence. The last two run the real command
  against a real Redis, because they are about what the supervisor does under a failure rather than
  about what a scripted target can be made to say. They also settled a question the manual rehearsal
  could not: freezing Redis with `SIGSTOP` does not discard the write, because a paused Redis applies
  its socket buffer when it resumes, so the fixture makes the control plane silent through a proxy
  that drops the bytes. "No record was written" is then a fact, not a race.
- The launch preflight has a second life. Every re-read runs `adapter.Check` again, so an
  application that lowers a `retry_after` under a worker's timeout, or loses pcntl under a
  `--timeout`, is the contradiction the launch would have been refused over — found after the
  launch. It is published in `capabilities.contradiction` and as
  `gohorizon_capabilities_contradiction`, logged once when it appears, changes or clears, and
  never enforced: the workers are already running, and a health read must not stop a pool that is
  doing its job (docs/adr/0004 item 7). A descriptor this service cannot read claims nothing and
  is not a contradiction, so it clears the field rather than inventing one.
- A failed re-read is debounced, because a PHP run that times out once is not a deployment that
  lost its package. One failure keeps the last answer and only records that it could not be
  refreshed; `probeFailureThreshold` (2) consecutive failures publish the read-only state, and
  any read that answers — an unknown schema included — resets the count, so an application that
  fails once in a while never loses its controls. The startup read has nothing to keep, so a
  failure there is still published as read-only immediately, exactly as before.
- The descriptor dates its answer and repeats the launch's objection. `last_read_at` and
  `contradiction` travel with the document the controls are gated on, so a screen that only polls
  `/api/v1/capabilities` can say that its answer is five minutes old or that the pool is running a
  configuration the launch would have refused — the two states health reports for a monitor,
  without a second poll for either. The dashboard draws them above the re-read control as a notice
  rather than a gate: neither withholds a control, because the pool keeps running either way. A
  stale *readable* descriptor is the state worth saying out loud; a read-only one draws no
  staleness line, since its reads are failing by definition and the banner already carries that
  age. Freshness is also the one place the launch document and a forced re-read legitimately
  differ: the contract test compares every other field and requires the re-read's instant to be no
  older than the launch read's. The document is built from one snapshot rather than from four
  reads of the provider, so an answer and the dates printed beside it always describe the same
  read even when a probe publishes while a client is being answered.
- The endpoint publishes what the application reports about itself, including its Laravel and
  PHP versions and event list. It does not publish payloads, credentials or keys; the package
  already omits `has_password` values, and the probe ignores them.
- Broken payloads stay distinguishable from unknown schemas: one fills `error` with the artisan
  output, the other with the schema numbers, so an operator can tell a missing package from an
  older one.
- An unknown schema degrades startup instead of stopping it. `supervisor.New` skips the launch
  preflight with a warning, exactly as it does when the command cannot answer (docs/adr/0001,
  docs/adr/0002), and the endpoint publishes `available: false` with both versions; the
  deployment keeps supervising its pool and loses only its controls, so the operator sees the
  reason on the page rather than a service that never came up. Nothing is read from the
  payload, which is the refusal the schema number exists for.
- `internal/adapter` now keeps the identifiers and events it only ignored before, and the
  package's `events` list replaces the illustrative `operations` array in the fixture: the
  operations map is this service's derivation, not a field the package sends.
- Tests: `internal/api/capabilities_test.go` covers the published descriptor, the unavailable
    adapter, the unknown schema, the session/read-only rules and the refusal of all three actions
  when the descriptor is unreadable (the same role, token and report succeed when it is not);
  `web/src/capabilities.test.ts` covers the gating, including the transient-failure and
  per-action cases, and `web/src/useCapabilities.test.ts` the refresh — the interval, a
  descriptor that becomes readable, a failed refresh keeping the last answer, and the 401 that
  ends the session; `tests/integration`
  drives the real binary through the endpoint against the application's own payload, against a
  PHP that refuses the probe, and against one that answers an unknown schema — where a signed-in
  operator's retry, delete and restart are refused and the worker is still the one running.
  `POST /api/v1/capabilities/refresh` is covered in `internal/api/capabilities_test.go` (the
  role, the token, the answer it publishes and the record it writes),
  `internal/supervisor/service_test.go` (a forced read publishes its answer, a failure
  included) and `tests/integration`, which repairs the application's answer while the service
  runs and confirms it with one call, and separately stops the application reporting a telemetry
  stream under an answer it can still read — where the refreshed document has to lose the stream,
  withhold `telemetry` with its reason, keep `read_only_since` at zero and leave the history route
  answering 503 in the same words, so a re-read that only moved the availability bit would fail.

  `tests/browser/smoke.spec.ts` repairs a refusing deployment in place — the executable it
  already runs starts answering the probe — and asserts the controls come back on the page that
  was already open, which is the service's re-read plus the dashboard's refresh, with neither a
  restart nor a reload. Two deployments are repaired there, because a repair is one-way: one on
  the workers screen, where the restart returns with its column, and one on the failed screen,
  where the open panel gains an enabled `Retry` and `Delete` and the read's answer outlives the
  banner it replaced.

  `internal/supervisor/service_test.go` covers the re-read, the loop that stops with the service
  and the report's capabilities state.

  `internal/api/prometheus_test.go` and `internal/api/router_test.go` cover the gauge and the health field,
  `TestCapabilitiesDatesTheAnswerAndRepeatsTheLaunchsObjection` covers the two fields the document
  publishes about its own read (and their absence before a first answer), the service tests pin
  the accessors to the report they belong to, and `web/src/capabilities.test.ts` covers
  `descriptorNotice` — the contradiction, the two-minute mark, a descriptor that dates nothing and
  a read-only deployment that leaves staleness to its banner — and
  `TestCapabilitiesWithholdWhatThePayloadCannotSupport` / `...WhenNoConnectionHasAQueue` cover
  the derivation and the invariant that every withheld entry has a reason, and
  `TestCapabilitiesKeepTheRestartWithoutPCNTLAndPublishItsCost` pins the decision about pcntl — the
  restart still offered with no reason, one consequence naming the extension and the job it
  costs, the route still accepting the action, and no consequence at all for an application that
  can trap the signal;
  `internal/adapter/payload_schema_test.go` pins the refusal behind each published payload
  schema, and the acceptance contract test compares `payload_schemas` with the schemas the
  fixture's `gohorizon:inspect` and `gohorizon:failed:list` actually print. The second broker
  adapter that would make the descriptor earn its keep is still deferred.
