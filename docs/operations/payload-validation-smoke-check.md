# Smoke check: payload validation (after PR #35)

The runner refuses a `provider.fetch-and-store` payload that fails its schema. The refusal is a discard, not
a retry, so the job is acknowledged, counted once, and never dead-lettered. Run this after deploying a build
that includes PR #35 (`pkg/jobs/schemas`, `internal/jobs/runner.go`). The check writes one record to the
jobs stream, so run it in a non-production environment, or accept one extra discarded record in production.

Set the values for the environment under test:

```sh
BASE="https://<service host>"       # the GoHorizon service, from the deployment
APP="<application>"                 # the configured application name
ENV="<environment>"                 # the configured environment name
PIPELINE="<pipeline>"               # a pipeline that lists provider.fetch-and-store
KEY="gohorizon:$APP:$ENV:jobs:$PIPELINE"
```

## 1. The service is up

```sh
curl -s -o /dev/null -w '%{http_code}\n' "$BASE/api/v1/health"
```

Pass: `200`. A `503` means the service reports not-ok. Stop here and read `GET /api/v1/health`.

## 2. Record the counters

```sh
redis-cli GET "$KEY:handled"
redis-cli GET "$KEY:discarded"
redis-cli GET "$KEY:dead_lettered"
redis-cli XLEN "$KEY:dead"
```

A missing key reads as empty; treat it as `0`.

## 3. Send one schema-invalid job

`record_id` is a number, and the schema requires a string. The envelope is otherwise valid v1.

```sh
JOB='{"protocol_version":1,"job_id":"01SMOKE0000000000000000000","application":"'"$APP"'","pipeline":"'"$PIPELINE"'","handler":"provider.fetch-and-store","idempotency_key":"smoke:d4:1","payload":{"source":"smoke","record_id":12345,"data":{}},"limits":{"timeout_seconds":120,"max_attempts":5}}'
redis-cli XADD "$KEY" '*' payload "$JOB"
```

Pass: `XADD` returns an entry ID. The job ID and idempotency key are fixed, so run this once per environment. A
second run needs a fresh ULID for `job_id`.

## 4. Compare after the runner has read it

Wait about 10 seconds, then repeat step 2.

Pass, all of:

- `discarded` is exactly one higher than before.
- `handled` is unchanged.
- `dead_lettered` is unchanged, and the `dead` stream length is unchanged.
- The service log has `discarding a job this runner cannot route` with a `reason` of `payload refused: …`
  naming `record_id`, and the entry ID from the `XADD`.

Fail if `dead` grew or `handled` changed. A dead-letter means the refusal took the retry path; roll back.

## 5. Clean up

The entry was acknowledged, so nothing is left to delete. Do not re-send it.

See `GoHorizonJobsDiscarding` in `docs/runbook.md` for what the discard count means when it keeps rising.
