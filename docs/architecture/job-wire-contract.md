# Job wire contract (protocol v1)

_Status: describes what the code does at `main` today. It changes no code, wire format or persisted data.
Protocol v1 is the only version this service reads. The gaps in §9 are findings, not changes, and each needs a
decision before anything is altered._

## Status and stability

This document is the public contract for the job wire format and the `pkg/jobs` identifiers producers and handlers
use. It is supported under [ADR 0019](../adr/0019-public-contract-versioning.md). Before that ADR, `pkg/jobs` was public
in the repository only.

**Covered:** protocol v1 as specified in §§1 to 8 and §§11 to 12: the stream key and field, the envelope fields and rules in
§2, the limits in §3, the two rejection classes in §4, the dead-letter script in §6 and the results stream in §12. The
exported identifiers of `pkg/jobs`: `Version`,
`MaxPayloadBytes`, `MaxIdempotencyKeyLength`, `Limits`, `Envelope`, `Decode`, `Envelope.Validate`, `Envelope.Timeout`,
`Handler` and `HandlerFunc`, and the batch types `BatchHandler`, `Outcome` and `Result` with its values `Ack`, `Retry` and
`Discard` (`pkg/jobs/batch.go`). The payload schemas in `pkg/jobs/schemas/`.

**Not covered:** `internal/` packages; a handler's payload beyond its schema (§7); the wording of operator surfaces (§8);
and the known gaps in §9 until a decision changes them.

**Versioning.** Protocol v1 is the only version. Within v1, an additive optional envelope field needs no version
change, and readers ignore fields they do not know. A breaking change needs a new `protocol_version`, shipped first as
a Go release. The Go module follows semantic versioning: a breaking change to an exported identifier takes a new major
version and a new module path.

**Deprecation.** A deprecated field or identifier is marked in this document and in the changelog at least six months
before it is removed. A removal is never made in a patch release.

**Support.** After protocol v2 ships, v1 is supported for twelve months.

## 1. What a producer publishes

A producer appends one Redis stream entry per job, with `XADD` and no `MAXLEN`. The entry has one field,
`payload`, whose value is the envelope as a JSON document.

- **Stream key:** `gohorizon:{application}:{environment}:jobs:{pipeline}`. `application` and `environment` are the
  service's own identity, and `pipeline` must match `^[a-z0-9][a-z0-9-]*$` (`internal/redis/keys.go`).
- **Consumer group:** the key with `:workers` appended. Created by the service at startup.
- **No trimming.** A job is work that has not run. Trimming the stream would discard it (ADR 0015, item 4).

Producers must not write the consumer group, the `:dead`, `:handled`, `:discarded` or `:dead_lettered` keys. The
service owns them.

## 2. The envelope

`pkg/jobs/envelope.go` is the reference. All fields are JSON.

| Field | Type | Required | Bounds | Meaning |
|---|---|---|---|---|
| `protocol_version` | integer | yes | must equal `1` | Only version read. Other values are discarded (§4). |
| `job_id` | string | yes | 1–128 bytes | Identifies one logical submission. Retries reuse it (§5). |
| `application` | string | yes | `^[a-z0-9][a-z0-9-]*$` | Must equal the service's application, or the entry is discarded. |
| `pipeline` | string | yes | `^[a-z0-9][a-z0-9-]*$` | Must equal the pipeline of the stream the entry sits in. |
| `handler` | string | yes | 1–200 bytes | Routes to a registered handler. Unregistered names are discarded. |
| `idempotency_key` | string | yes | 1–200 bytes | The key the handler's own store uses to make effects idempotent (§5). |
| `payload` | JSON value | yes | non-empty; at most 1 MiB (1,048,576 bytes) | Business data. The runner does not read it. The handler does. |
| `limits.timeout_seconds` | integer | no | `0` or more | Bound for one attempt. `0` takes the runner's default. |
| `limits.max_attempts` | integer | no | `0` or more | Deliveries before dead-lettering. `0` means no limit (§3). |
| `trace_id` | string | no | none stated | Carried for correlation. Not interpreted. |

Unknown fields are ignored (`pkg/jobs/envelope.go`, `Decode`). A field this table does not list is not part of v1,
even if a reader accepts it.

## 3. Limits

- **`timeout_seconds`** bounds one attempt. A negative value is discarded.
- **`max_attempts`** counts deliveries of the entry. When a handler fails and the delivery count has reached
  `max_attempts`, the runner dead-letters the entry (ADR 0016). `0` means no limit: the entry is redelivered until
  it succeeds. A negative value is discarded.

## 4. Validation and the two kinds of rejection

The runner decodes and validates each entry before it runs anything. Two outcomes exist. They are kept apart
because they mean different things to an operator.

**Permanent rejection (discard).** The entry is acknowledged and counted under `discarded`. It is not retried,
because no redelivery can fix it. The runner discards when:

- the entry has no `payload` field;
- the envelope does not decode, or fails any rule in §2 (including `protocol_version` other than `1`);
- the entry belongs to another application or pipeline;
- no handler is registered for `handler`.

**Handler failure (retry).** The handler returns an error. The entry stays pending. It is redelivered after
`DefaultClaimIdle` (five minutes, `internal/jobs/runner.go`), until it succeeds or reaches `max_attempts`. See §9,
gap 2.

An entry whose handler returns nil is acknowledged after the handler's write completes.

## 5. Delivery semantics

- **At-least-once.** An entry is acknowledged only after its handler returns nil. A crash before that causes
  redelivery to the same handler.
- **No submission-level deduplication.** Two `XADD`s with the same `job_id` are two entries and two deliveries
  (design §10.6).
- **Producer contract.** A producer reuses the same `job_id` and `idempotency_key` for every retry of one logical
  submission. A retry after an unknown outcome may create a second delivery, and the same keys let the handler
  recognise it.
- **Handler responsibility.** The handler makes its effects idempotent, keyed on `idempotency_key`. The MySQL sink
  does this with `INSERT … ON DUPLICATE KEY UPDATE` on the application's unique key (ADR 0015, item 2). That is one
  handler's implementation. It is not a guarantee GoHorizon gives for every handler.

## 6. Dead-letter behaviour

When the runner dead-letters an entry, one Redis script (`docs/architecture/contract/dead-letter.lua`, the text the
runner runs; a test in `internal/redis` keeps the two identical). Every consumer of a job stream runs this text, in any
language, when it dead-letters an entry:

1. checks the entry is still pending for the group and has reached `max_attempts`;
2. copies the entry, with its payload, to `gohorizon:…:jobs:{pipeline}:dead`, recording `source_id`, `attempts` and
   `reason`;
3. increments the durable count `…:dead_lettered`;
4. appends a `dead_lettered` result to `…:results` (§12);
5. acknowledges the original.

If the entry is no longer pending, the script copies nothing and returns 0. A retry after a lost reply therefore
copies nothing twice, which `TestDeadLetterRetryAfterALostReplyCopiesNothingTwice` checks against a live Redis.

Dead-lettered entries are not discarded entries. Their count is `dead_lettered`, separate from `discarded` (ADR 0016).

## 7. Handler payloads are not part of the envelope

The runner treats `payload` as opaque. Each handler defines its own payload schema. The MySQL sink (`internal/jobs/provider/handler.go`,
`Payload`) requires:

- `source`: non-empty string, at most 200 bytes;
- `record_id`: non-empty string, at most 200 bytes;
- `observed_at`: optional RFC 3339 string;
- `data`: the record, stored unchanged.

A handler that cannot decode its payload returns an error, so under §4 it is a handler failure and is retried.

## 8. Operator visibility

- `jobs[].discarded` in `GET /api/v1/health` (lifetime total).
- `gohorizon_jobs_discarded_total{pipeline}` in `/metrics`, with the `GoHorizonJobsDiscarding` warning alert.
- `jobs[].dead_lettered` in health, `gohorizon_jobs_dead_lettered_total{pipeline}`, with the
  `GoHorizonJobsDeadLettered` critical alert.
- The service log line that names the entry and the reason for each discard.
- A transient submission failure (a producer's `XADD` fails before reaching Redis, or times out with an unknown
  outcome) creates no entry, so none of the above shows it. The producer is the only party that sees it.

## 9. Known gaps (findings, not yet decided)

Each gap is confirmed in code. None is changed by this document.

1. **Resolved: the PHP publisher sets `limits.max_attempts`.** It defaults to 5 and refuses 0 or a negative value
   (`DefaultMaxAttempts` in `packages/laravel/src/Jobs/JobPublisher.php`, PR #22). A PHP producer that asks for no
   limit cannot publish one. Entries published before that change have no `max_attempts`, so they still have no limit.
2. **Handler failures on malformed payloads are retried without bound when `max_attempts` is `0`.** A payload the
   sink cannot decode is a handler failure (§7), so it stays pending and is redelivered. The PHP publisher checks
   the sink's payload shape before it publishes, so a PHP producer should not create such an entry. A producer in
   another language has no such check. Its entries are retried without bound unless it sets `max_attempts`, which
   the contract does not yet require (§5, §10.10 of the design).
3. **The envelope does not define the handler payload.** The PHP publisher enforces the MySQL sink's schema (§7).
   A second handler would need its own rules, and the contract has no place for them yet.
4. **Handler names differ between producers.** PHP accepts `^[A-Za-z0-9][A-Za-z0-9._:-]*$`. Go accepts any non-empty
   name of up to 200 bytes. PHP is stricter, so no PHP-published name is refused by Go. A Go or Node producer would
   have no such check.
5. **No producer-side visibility** of submission failures (§8).
6. **No uniqueness check on `job_id`** at submission (design §10.6).
7. **`trace_id` is not produced** by the PHP publisher, and it is not interpreted by the service.

## 10. Conformance

`tests/integration/conformance_test.go` (`TestTheWireContractConformance`) checks the behaviour below against a live
Redis, with a Go runner in-process. It writes each envelope with a raw `XADD` of the JSON under `payload`, which is
what any producer does, and it needs no PHP and no application database. It runs when `GOHORIZON_E2E=1` is set,
and skips without Redis.

It checks that:

- a valid v1 envelope is executed and acknowledged;
- unknown fields are ignored;
- `protocol_version` other than `1` is discarded and counted;
- the bounds in §2 are enforced at the limit and one past it: `job_id` 128 bytes, `handler` and `idempotency_key`
  200 bytes, `payload` 1 MiB;
- an unregistered handler, a foreign application and a foreign pipeline are discarded;
- a failing handler is retried, and dead-lettered once `max_attempts` is reached;
- a completed entry appends one result to `…:results` with the envelope's identifiers and outcome, a dead-lettered entry appends a `dead_lettered` result, and the stream holds one result per completed entry.

Each case waits until the runner's counters move by exactly the expected amount and nothing is left pending on the
group, so an outcome that is merely wrong fails the case.

Not covered by this suite:

- **Lost dead-letter reply (§6).** Covered by `TestDeadLetterRetryAfterALostReplyCopiesNothingTwice` in
  `internal/redis`, which runs against live Redis.
- **A running service process.** The suite drives the runner, not the `gohorizon` binary. The binary's end-to-end path
  is covered by the existing integration tests.
- **The PHP publisher's remaining behaviour.** `tests/integration/conformance_php_test.go` publishes through the
  fixture's `JobPublisher` and checks the producer side: a valid envelope is executed, a 200-byte key is accepted, a
  201-byte key is refused before it reaches the stream, and the attempt count the publisher names is honoured. Its
  other bounds (`job_id`, payload, unknown fields, foreign routing) are covered by the Go suite, which writes them raw.

## 11. Compatibility

The rules are the ones the product owner approved (design §10.5):

- An additive optional field needs no version change. Readers ignore unknown fields.
- A breaking change needs a new `protocol_version`, shipped first as a Go release.
- A previous version stays readable for at least twelve months after its successor ships.
- A deprecation is announced at least six months before removal.
- Consumers upgrade before producers. An older reader discards a newer entry (§4).

## 12. Results (completion signal)

A producer that triggers further work when a job finishes can follow the results stream of the pipeline.
The service appends one result to it in the same Redis script that acknowledges the entry or moves it to
the dead-letter stream, so a completed entry has exactly one result. A retry after a lost reply appends
nothing, because the entry is no longer pending.

- **Stream key:** `gohorizon:{application}:{environment}:jobs:{pipeline}:results`. The service writes it.
  Producers and initiators read it; they never write it.
- **Who writes a result:** the runner writes `handled` and `discarded` on the acknowledgement script and
  `dead_lettered` through the dead-letter script (§6, `docs/architecture/contract/dead-letter.lua`). The
  router is a consumer of its source stream too: it writes `routed` when it copies an entry to its target
  pipeline and acknowledges the source entry, and `dead_lettered` when it parks an unroutable entry on the
  source stream. An external worker that consumes a pipeline writes `handled`, `discarded` or
  `dead_lettered` on that pipeline's results stream in the same step as its acknowledgement.

Each result entry is a flat Redis stream entry with these fields:

| Field | Meaning |
|---|---|
| `job_id` | The envelope's `job_id`. Empty when the entry could not be decoded (a discard or dead-letter of a malformed entry). |
| `idempotency_key` | The envelope's `idempotency_key`. Empty under the same condition. |
| `outcome` | One of `handled`, `discarded`, `dead_lettered`, `routed`. |
| `attempts` | Deliveries of the entry at completion, decimal. |
| `reason` | The failure or refusal reason. Empty for `handled` and `routed`. |
| `finished_at` | When the result was written, unix seconds from the Redis server's `TIME`. |

Outcomes:

| Outcome | Written by | Meaning |
|---|---|---|
| `handled` | runner | The handler returned nil and the entry was acknowledged. |
| `discarded` | runner | The entry was acknowledged without running, because no redelivery could fix it (§4). |
| `dead_lettered` | runner, router | The entry was moved to the dead-letter stream (§6). |
| `routed` | router | The entry was copied to its target pipeline and the source entry was acknowledged. It does not mean the handler ran; the target pipeline's consumer writes that result. |

**Reading.** An initiator reads the stream with its own consumer group and treats `job_id` as the
deduplication key. Two submissions with the same `job_id` are two entries and can produce two results
(§5); the producer contract's reuse of `job_id` on retry is what makes the key usable. The entries carry
`job_id` and `idempotency_key` only — no payload.

**Retention.** The service never trims the results stream: there is no `MAXLEN`, and nothing removes an
entry on write. A result stays until the initiator that reads it acknowledges and deletes it in its own
consumer group (`XACK` then `XDEL`), or an operator trims the stream after checking the group's pending
entries. This keeps the completion signal durable when the initiator is slow or down; the cost is that a
stream nobody reads grows until an operator trims it. GoHorizon does not trim results automatically
because a length or age cap could remove a result an initiator had not read yet.

**Compatibility.** The results stream is additive: `protocol_version` does not change, and a producer
that does not read it is unaffected (`docs/architecture/open-core-design.md` §10.8).
