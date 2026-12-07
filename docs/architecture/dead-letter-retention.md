# Retention of job streams and the dead-letter stream

Status: step 1 is implemented (PR #9): the durable dead-letter total (§2), the backlog gauge and
its warning, and the read-status alert. Step 2 is implemented: the ack script deletes an entry
with its acknowledgement, and the product owner accepted that handled payloads are not kept. A
dead-lettered entry's payload is still kept in the dead-letter stream. Legacy acknowledged entries
already in a stream are not removed. Step 3 in §6 is implemented under
[ADR 0017](../adr/0017-dead-letter-requeue-and-purge.md) (accepted), which adds operator requeue and purge. The thresholds in the shipped
rules are placeholders until load testing. It builds on [ADR 0015](../adr/0015-job-execution-plane.md) (native
jobs) and [ADR 0016](../adr/0016-attempt-limit-and-public-contract.md) (dead-lettering).

## 1. Current state

Verified in the code at commit `404d423` (main):

| Stream | Key | Written by | Trimmed or deleted? | Read for a count? |
|---|---|---|---|---|
| Job stream | `…:jobs:{pipeline}` | producers (outside this repository); consumed by the runner | No | No |
| Dead-letter stream | `…:jobs:{pipeline}:dead` | the dead-letter script (`internal/redis/jobs.go`) | No | Yes: `XLEN` in `DeadLetteredJobs` gives the lifetime count |

- `XACK` in the handled path (`internal/redis/jobs.go`, around line 98) and in the dead-letter script
  (line 285) marks an entry done, but it does not remove it. Acknowledged entries stay in the stream.
- No code calls `XTRIM`, `XDEL` or `MAXLEN`, apart from the dead-letter script's `XADD`.
- `MaxPayloadBytes` is 1 MiB (`pkg/jobs/envelope.go`). One entry can therefore be up to about 1 MiB.
- The persistence guard (`RequireForJobs`) requires `maxmemory_policy noeviction`. Redis therefore
  never drops a job to free memory. When it reaches `maxmemory`, writes fail.

So both streams grow without bound. The job stream grows with every job ever enqueued, and the
dead-letter stream grows with every exhausted job.

## 2. Problem 1: the dead-letter count cannot follow a trim

The lifetime count `DeadLettered` is the length of the dead-letter stream. Trimming the stream would
lower the count, and the Prometheus counter `gohorizon_jobs_dead_lettered_total` would fall.

`increase()` reads a fall in a counter as a reset. After a trim that removes 8 entries and leaves 2,
the next scrape sees 10 then 2. `increase()` counts the 2 as new increases, so
`GoHorizonJobsDeadLettered` (which pages on any increase in 15 minutes) would fire with no new dead
letter. The runner also seeds its lifetime count from `XLEN` on restart, so the dashboard and the
health report would show the lower value too.

**Requirement:** before the dead-letter stream is ever trimmed, the lifetime count must live in its
own durable key. Proposed: `…:jobs:{pipeline}:dead_lettered`, incremented in the same dead-letter
script as the `XADD` (as `handled` and `discarded` already are, ADR 0015). The first read seeds it
once from `XLEN`, so existing deployments keep their count.

This reverses ADR 0016 decision 3 ("no separate counter"). That decision was made for a stream that
was never trimmed. It needs a new ADR or an amendment.

## 3. Problem 2: dead-lettered jobs are unresolved work

A dead-lettered job has not run, and nothing retries it. The runbook says so and warns against
trimming. Automatic trimming by age or by length would delete work silently, and the alert would
clear without anything being resolved. **Recommendation: no automatic trimming of the dead-letter
stream.**

Options for the dead-letter stream:

| Option | Effect | Verdict |
|---|---|---|
| A. Keep unbounded; alert on size | Growth is visible. The existing alert pages on every new dead letter. A new alert on stream length gives early warning. | **Recommended now.** No schema change beyond the counter key in §2. |
| B. Operator requeue or purge | An admin action moves one entry back to the job stream (attempts reset) or deletes it. Run in one atomic script, with the actor recorded in the audit log. | **Recommended as the next step.** It gives the dead stream a way to shrink without loss. Needs its own ADR and a UI or CLI decision. |
| C. Age-based trim (`XTRIM MINID`) | Deletes entries older than a window. | Rejected as a default. Loses work. Only with an explicit product decision that old dead jobs are worthless. |
| D. Length cap (`MAXLEN ~`) | Deletes the oldest entries beyond a count. | Rejected for the same reason as C. |

Size alert for option A: a new gauge `gohorizon_jobs_dead_letter_length{pipeline}` from `XLEN`, with a
warning (not critical) threshold. The threshold is a product choice; no number is proposed here.

Payload size is the other driver. Each dead entry keeps its full payload, up to 1 MiB. Option E in §4
does not address this. A possible follow-up is to keep a reference to the original entry instead of
the payload, but that makes the dead-letter stream depend on the job stream's retention, so it should
wait until option B exists.

## 4. Problem 3: the job stream keeps every acknowledged entry

Acknowledged entries are finished work. Keeping them costs memory, and nothing reads them: the
handled and discarded counts are already durable keys, and only the dead-letter count reads a
stream length.

**Proposal:** delete the entry in the same script that acknowledges it, so the stream holds only
pending work.

- Handled path: `XACK` and `XDEL` in one script. The handled counter is incremented in that script
  too, so the count is not lost.
- Dead-letter path: the script already copies the entry, acks it and bumps the new counter. Adding
  `XDEL` to that script keeps the dead-letter copy as the only record.

Risks to check before approval:

- An entry deleted after a handler ran leaves no payload in Redis. Debugging a job then depends on the
  logs and the audit record. Whether that is acceptable is a product decision.
- The application's own idempotency ledger (`MaxIdempotencyKeyLength`) must not depend on the job
  stream still holding the entry. Producers should be checked.
- Producers write to the stream from outside this repository. Their own length or ID assumptions need
  checking, since stream IDs are time-based and deleting entries does not change them.

## 5. Problem 4: `noeviction` turns memory growth into an outage

With `noeviction`, a full Redis refuses `XADD`. Producers then fail to enqueue, and no job is lost
silently, but no new job runs either. Trimming (§3, §4) changes how fast memory fills. It does not
change the failure. The proposal therefore also needs:

- An alert on `used_memory / maxmemory` (Redis `INFO memory`) with a warning well before the limit.
  The scrape source and threshold need deciding; the existing exporter may or may not expose it.
- A note in the runbook on what a producer does when `XADD` is refused.

## 6. Recommendation

1. **Now, small:** add the durable dead-letter counter key (§2) with its seeding rule, and the
   dead-letter length gauge with a warning alert (§3, option A). Keep the no-trim rule.
2. **Next, after approval:** delete acknowledged entries in the ack script (§4).
3. **Later:** operator requeue or purge for dead-lettered entries (§3, option B), with its own ADR.
4. **Not proposed:** age-based or size-based trimming of the dead-letter stream (§3, C and D).

## 7. Approvals needed

| Change | Why it needs approval |
|---|---|
| New key `…:jobs:{pipeline}:dead_lettered` | Persisted schema change (handoff §7). |
| Reverse ADR 0016 decision 3 | Decision recorded in an accepted ADR. |
| Delete acknowledged entries (§4) | Changes what Redis keeps after a job runs; affects debugging. |
| New gauges and alerts (§3, §5) | Public metric names and paging rules. |
| Runbook update | The runbook currently says the stream must not be trimmed. That warning stays until option B exists. |
| Memory thresholds (§5) | Operational values for the product owner and the operator. |

No change in this proposal touches the licence work or the other session's files.

## 8. Open questions

- Should dead-lettered jobs ever expire, and if so after how long? (Product.)
- Is losing the payload of a handled job acceptable once §4 lands? (Product.)
- Who may requeue or purge a dead-lettered job, and how is it recorded? (Product, then ADR.)
- Which Redis memory threshold should page? (Operations.)
