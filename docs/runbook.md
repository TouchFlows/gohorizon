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
