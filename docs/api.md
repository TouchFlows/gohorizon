# API reference

_The routes the service serves today, with their requests, responses and status codes. Authentication, roles and CSRF are described in [implementation status](implementation-status.md) and architecture decisions 0009–0014._

## Status and stability

This document is the public contract for the `/api/v1` routes. It is published from the merge of the change
that added this section. Before that, the routes were served but not declared public. The product owner's
decision to make them public (`docs/architecture/open-core-design.md` §3.1) and this publication are separate
steps. This section is the publication.

**Covered:** every `/api/v1` route in the inventory below, the JSON fields and status codes this document
describes, and the Prometheus text at `/metrics` (metric names and labels). **Not covered:** the dashboard
bundle and its client routes, and any field this document does not describe.

**Versioning.** The major version is in the path. Within `v1`, the service may add a route, an optional request
parameter, or a response field. Clients must ignore response fields they do not know. A change that removes or
renames a route or field, changes a field's meaning or type, makes an optional parameter required, or changes a
documented status code is breaking and needs `/api/v2`.

**Deprecation.** A route or field that will be removed is marked deprecated in this document and in the release
notes, at least six months before removal. A removal is never made in a patch release.

**Support.** After `/api/v2` ships, `v1` is supported for at least twelve months.

**Errors.** The routes answer errors with a JSON object, `{"error": "<message>"}`, and the status code the route
documents. The message is for people, so clients branch on the status code, not on the message text. The one
exception is an unexpected server failure, which answers `500` with the plain text `internal server error`. A read
whose operation the application withholds answers `503` with the descriptor's reason in `error`.

**Authentication.** Today a signed-in browser session, created by `POST /api/v1/session`, is the only way in.
Every mutating route also needs the `X-CSRF-Token` header (docs/adr/0009, docs/adr/0011), except a request that
presents a machine token. A machine client sends `Authorization: Bearer <token>` instead of a session cookie. A
read token is answered as a viewer and can read. An operator action needs the token to act for a person: the
request also sends `X-GoHorizon-On-Behalf-Of: <assertion>`, an Ed25519-signed assertion naming a configured user
(docs/adr/0020). The assertion is valid for five minutes at most, bound to one instance and one token, and good
for one use. The action is then checked against the lower of that user's role and the token's permission, so a
viewer named in an assertion is refused an operator action. A request without a valid assertion is refused.
A request with a bearer header is judged by that token alone: a session cookie it also carries is
ignored, and a refused token is refused rather than falling back to the cookie. Tokens are created, rotated and
revoked on the host with `gohorizon token`, and an operator-action token's assertion key is registered or replaced
with `gohorizon token create|rekey --assertion-key` (docs/adr/0018, docs/adr/0020). Every token-authenticated
read and every refused bearer credential writes a `token-request` audit record. That includes `POST /api/v1/session`,
which answers a bad bearer with `401 authentication required` like `GET` does, and `DELETE /api/v1/session`, which
records the refusal but still clears the cookie and answers `204`. A delegated action writes one record with the target
and `detail` naming the token (docs/adr/0010). Do not build automation on session cookies.

**Roles.** Reads need any signed-in role. Restart, failed-job retry and failed-job delete need the `operator` role
or above. Capability refresh needs the `administrator` role.

**Availability.** Without `server.auth.users`, the read routes answer without a session, and the session and
mutating routes are not mounted.

### Route inventory

| Method and path | Role | Mutating | Also needs |
|---|---|---|---|
| `POST /api/v1/session` | none (sign-in) | no | auth configured |
| `GET /api/v1/session` | any signed-in | no | auth configured |
| `DELETE /api/v1/session` | any signed-in | no | auth configured |
| `GET /api/v1/health` | any signed-in | no | |
| `GET /api/v1/metrics` | any signed-in | no | telemetry capability |
| `GET /api/v1/jobs` | any signed-in | no | telemetry capability |
| `GET /api/v1/jobs/{id}` | any signed-in | no | telemetry capability |
| `GET /api/v1/failed` | any signed-in | no | failed-jobs-list capability |
| `POST /api/v1/failed/{job}/retry` | `operator` | yes | failed-job-retry capability |
| `DELETE /api/v1/failed/{job}` | `operator` | yes | failed-job-delete capability |
| `POST /api/v1/workers/{worker}/restart` | `operator` | yes | restart-workers capability |
| `GET /api/v1/capabilities` | any signed-in | no | |
| `POST /api/v1/capabilities/refresh` | `administrator` | yes | |

The capability column names the application's descriptor operation that must be available for the route to act.
The read routes refuse with the descriptor's own reason when the operation is unavailable.

`GET /api/v1/health` returns the service report as JSON: `status`, `version`, `application`, `environment`,
`uptime_seconds`, `started_at`, `starts`, `lock`, `telemetry`, `queues`, `capabilities`, `supervisors` and `jobs`.
It answers 503 only when the supervisor has lost its ownership lock, so a probe can use the code alone.
`status` is `degraded` for that loss and for a broken watched unit; a unit that is broken keeps the code at 200.
Each watched systemd unit (`systemd_unit`) is a row under `units`: `name`, `load_state`, `active_state`,
`sub_state`, `result`, `starts` (made by GoHorizon), `restarts` (systemd's counter, current only while `readable` is true), `readable`, `broken`,
`broken_reason`, `note`, `last_error` and `observed_at`.
Each job stream those units consume (`stream`) is a row under `streams`: `application`, `pipeline`, `supervisors`,
`depth`, `last_success_at`, `failed_reads` and `error`. `depth` holds `unread`, `pending`, `oldest_unread_at`,
`oldest_pending_at`, `dead_letters` (in the dead-letter stream now) and `dead_lettered` (lifetime). It is absent,
with the reason in `error`, when the stream cannot be measured. A backlog does not change `status`.

`GET /api/v1/metrics?queue=default[&resolution=minute|hourly|daily][&from=…&to=…]`
returns one queue's persisted buckets as `{queue, resolution, from, to, buckets: [{start,
processed, released, failed, timed_out, duration_ms}]}`, oldest first.
`resolution` defaults to `minute`; the range is `[from, to)` in RFC 3339 and defaults to the last
hour, 24 hours or 30 days respectively. A missing
queue, an unknown resolution or a malformed range is a 400, unavailable history is a
503, and a store failure is a 500 that keeps the database path out of the response.

`GET /api/v1/jobs?[queue=…][outcome=…][limit=…][before=…]` returns one page of finished
attempts, newest first, as `{jobs: [{id, job_id, uuid, class, queue, connection, outcome,
attempts, duration_ms, finished_at, exception: {class, message} | null}], next_before}`.
`limit` defaults to 50 and may not exceed 200, `outcome` must be one of `processed`,
`released`, `failed` or `timed_out`, and `before` is the `next_before` of the previous page —
empty on the last page, so paging never needs a count. `GET /api/v1/jobs/{id}` returns one
job's newest attempt by identity: the uuid when Laravel published one, otherwise `id:` plus
the queue job id (the same `id:` fallback the recorder uses). A malformed query is a 400, an
unknown identity a 404, unavailable history a 503, and a store failure a 500 without the
database path.

`POST /api/v1/workers/{worker}/restart` asks one worker to stop gracefully, so its supervisor
starts a replacement in the same slot and the job in flight finishes instead of being killed;
the answer is 202 with `{worker, supervisor}`. The id is one `GET /api/v1/health` reports — the
API never takes a command, a path or a PID. It needs a session with the `operator` role or
above, and the `X-CSRF-Token` header repeating the value of the `gohorizon_csrf` cookie the
service sets at sign-in (readable by the bundle, `SameSite`, not `HttpOnly`). A worker nobody
runs is a 404 before anything reaches the pool, one that exits in between is a 409, and either
failed check is a 403 with an audit record saying what was missing. Without
`server.auth.users` the route is not mounted at all (docs/adr/0011).

`POST /api/v1/failed/{job}/retry` pushes one failed job back onto its queue under the same
session, role and token, and `DELETE /api/v1/failed/{job}` deletes it. The retry answers 202 with
`{job, queue}` because the work is queued; the delete answers 200 with the same body because the
record is already gone. Both are the application's own commands (`php artisan queue:retry` and
`queue:forget`), so GoHorizon neither writes a queue key nor re-publishes a payload itself
(docs/adr/0012). The application's store decides whether the record exists: a failed job it no
longer stores is a 404. Attempt history is read only to name the queue in the answer and the
audit record, never to refuse, so a failed record older than the history window is still
actionable and a deployment without history still retries and deletes.

`GET /api/v1/failed?[limit=…][before=…]` lists the application's own failed store as
`{failed_jobs: [{id, uuid, connection, queue, job, failed_at, exception}], next_before}`, newest
first, so the list names the records the two actions above act on instead of GoHorizon's pruned
attempt history (docs/adr/0013). The command behind it is
`php artisan gohorizon:failed:list --json`, which reads the configured failer; the payload is
never returned and `exception` is the redacted first line of the stored trace. `limit` defaults
to 50 and may not exceed 200, `before` is the `next_before` of the previous page and is empty on
the last page, and either being malformed is a 400. An application that cannot answer is a 503,
an empty store is `[]`, and any signed-in role may read it. Paging a database store is a keyset
query, so it stays one page per request; give the store an index on `(failed_at, id)` (or
`(failed_at, uuid)` for `database-uuids`) and the database seeks the page instead of sorting
the table (`docs/adr/0013`, decision 4).

`GET /api/v1/capabilities` publishes the descriptor startup read from
`php artisan gohorizon:capabilities --json`, as `{available, schema, package, package_version,
laravel, php, application, environment, default_connection, connections: {name: {driver,
retry_after}}, pcntl, telemetry_stream, events, operations}`. `available` is false when the
application could not answer or answered a schema this service does not understand; `error`
then says which, the descriptor fields are omitted, and the answer is still a 200. Either case
still supervises the pool: the deployment loses its controls, not its workers. `operations`
names what this service can do: `inspect_queues`, `telemetry`, `failed_jobs_list`,
`failed_job_retry` and `failed_job_delete` follow `available` because they run the package's
commands; `restart_workers` follows `available` alone, so a deployment whose descriptor cannot be
read is presented as read-only until it is repaired. `operation_consequences` says what an
operation this document offers will do beyond its name, and it is empty unless there is
something to say: where the application's PHP has no pcntl, `queue:work` cannot catch SIGTERM,
so `restart_workers` stops the worker at once and the job it is running is lost instead of
finishing first. The restart is still offered, because a deployment without the extension also
has no enforceable worker timeout, and that kill is the only recovery for a wedged worker, so
the cost is published beside the control rather than the control withheld. Any signed-in role may
read it; it is read-only and not cached (docs/adr/0014).

`POST /api/v1/capabilities/refresh` re-reads the descriptor now and answers with the same
document, so a repair can be confirmed without waiting out the 30-second interval or restarting
the service. It needs the administrator role and the token, because it starts a PHP command on
the application's host, it is recorded under `capability-refresh` with what the read found
(`readable: …` or `still read-only: …`), and it is deliberately not gated on the descriptor: the
deployment presented as read-only is exactly the one worth re-reading. A read that fails is
still a 200 with `available: false` and the reason (docs/adr/0014). A press that arrives while a
read is already running, or within ten seconds of the last answer, is refused with 429 (and
`Retry-After` for the cooldown) instead of starting another command, and that refusal is recorded
too: repeated presses cannot stack PHP runs behind the re-read loop.

The dashboard draws that call as `Re-read now` beside the read-only banner on the workers and
failed-jobs screens: an administrator sees it, it is disabled while the request is in flight,
and the outcome sits beside it (`Readable: schema 1, package gohorizon/laravel 0.1.0`,
`Still read-only: …`, or the refusal). The controls on the page then follow the answer without a
reload.

`GET /metrics` serves the state `/api/v1/health` reports in the Prometheus text format
(`text/plain; version=0.0.4; charset=utf-8`), without a client library:
`gohorizon_up`, `gohorizon_lock_held`,
`gohorizon_telemetry_events_total{result="event|duplicate|invalid|error"}`,
`gohorizon_queue_jobs{queue,state="pending|reserved|delayed"}`,
`gohorizon_workers{supervisor,state}` and `gohorizon_crash_looping_workers{supervisor}`.
The `error` result counts Redis failures that were retried, not failed jobs. A count the
driver could not report has no sample rather than a zero, and label values are escaped as
the format requires. `/metrics` stays unauthenticated, because Prometheus scrapes it without
a session; keep it behind the reverse proxy. `/api/v1/health` is behind the gate like the
rest of the API once `server.auth.users` is configured.
