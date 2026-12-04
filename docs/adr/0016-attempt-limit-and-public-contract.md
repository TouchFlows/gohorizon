# ADR 0016 — The attempt limit, the dead-letter stream and the public job contract

**Status:** accepted. Implements the open-core handoff §5 (priorities 1 and 2) and the retry
policy that ADR 0015 deferred. Approved by the product owner on the open-core design
(`docs/architecture/open-core-design.md` §3.1, §7 phases 1 and 3).

## Context

ADR 0015 carried `limits.max_attempts` but did not act on it, and said that refusing a delivery on
it "arrives with the dead-lettering it needs". Until now a native job that kept failing was
redelivered forever, and nothing moved it aside. The envelope and the handler interface were in
`internal/jobs`, so a licensed module outside this tree could not implement or register a handler.

## Decision

1. **`max_attempts` is enforced.** After a handler fails, the runner asks the store whether the
   entry has now been delivered `max_attempts` times. If so, the entry is dead-lettered. A limit of
   `0` means no limit, so an envelope that asks for none behaves as it always did. Negative values
   are still refused at decode.
2. **Dead-lettering is a copy, not a drop.** The entry, with its payload, is written to
   `jobs:{pipeline}:dead` with `source_id`, `attempts` and `reason`, and the original is acknowledged,
   all in one Redis script. The delivery count is read inside that script, so the decision and the
   copy see the same state. A crash cannot leave a job acknowledged but not copied, or copied and
   still pending. Rejected: dropping the entry after logging it. A job is work that has not run, and
   the logs are not a store.
3. **The dead-letter stream is not trimmed.** Its length is the total dead-lettered, so no separate
   counter is kept. Rejected: a counter beside it, which would be a second record of the same fact.
4. **Dead-lettered entries are not "discarded".** `discarded` keeps its meaning from ADR 0015: an
   entry no redelivery can route. An exhausted entry has its own count, `DeadLettered`. It is a lifetime
   total, like `handled` and `discarded`: the runner starts it from the dead-letter stream's length,
   so a restart does not reset it.
5. **The public contract is `pkg/jobs`.** The envelope, its validation, the constants and the
   `Handler` and `HandlerFunc` types move there, with no dependency on `internal/`. The runner stays
   in `internal/jobs`. Rejected: a separate `pkg/protocol` beside `pkg/jobs`. The envelope and
   handler are one contract, and two packages for it would be an abstraction with no second
   consumer (handoff §3C).

## Consequences

- `internal/redis` gains `JobsDead` and `DeadLetterJob`. `keys_test.go` asserts the new key.
- The runner's `Stream` interface gains `DeadLetterJob`. Its tests cover: exhausted, attempts left,
  no limit, and a failed step leaving the entry pending. A real-Redis test covers the script.
- The public API is `pkg/jobs`. Changing an exported name there is a public-API change and needs
  the versioning policy in `open-core-design.md` §3.2, which is not yet written.
- The count is exposed in three places: the health report (`jobs[].dead_lettered`), Prometheus
  (`gohorizon_jobs_dead_lettered_total{pipeline}`), and the overview's "Native pipelines" table, which
  marks a pipeline whose jobs are waiting. The dashboard had no native pipeline counters before, so the
  table shows all four. An alert, `GoHorizonJobsDeadLettered`, pages (severity `critical`) on any increase
  in fifteen minutes, because a dead-lettered job needs a person and nothing retries it. Its runbook section
  says how to read the stream and that a requeue is a manual decision.
- No licence check is added, and nothing in the execution path reads an edition.

## Amendment: the dead-letter count is its own key

Decisions 3 and 4 said the count is the dead-letter stream's length, and that nothing else records it.
That held only while the stream was never trimmed. The retention proposal
(`docs/architecture/dead-letter-retention.md` §2) made the trim an operator's option, and a count that fell
with the stream would look to Prometheus like a counter reset, so `GoHorizonJobsDeadLettered` could page with
no new dead letter.

The lifetime count is now `…:jobs:{pipeline}:dead_lettered`, incremented in the same script as the copy. A
deployment that has a stream but no count is seeded from the stream's length once, on the first read or move.
Its length, which falls when the stream is trimmed, is exposed separately as `gohorizon_jobs_dead_letter_backlog`
with the `GoHorizonJobsDeadLetterBacklog` warning. The stream is still not trimmed by the service.
