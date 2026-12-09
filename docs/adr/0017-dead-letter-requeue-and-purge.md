# ADR 0017 — Operator requeue and purge of dead-lettered native jobs

**Status:** accepted. The product owner has decided that purge exists and that both actions need
`operator`. The engineering review of this text is done; its two corrections are decisions 3 and 10 below.
The code (PR #41) was written before acceptance. Implements step 3 of
`docs/architecture/dead-letter-retention.md` §6, option B (§3).

## Context

ADR 0016 copies an exhausted job to `jobs:{pipeline}:dead` with its payload and keeps the stream
untrimmed, so the stream is the only copy of work that has not run. Nothing can shrink it except an
operator trimming it by hand, which the runbook forbids because it loses work. The runbook's
dead-letter section records the current procedure: a person reads the entry, decides, and requeues
it by hand with `XADD`, with no audit record and no way to remove an entry they have dealt with.

Since then the lifetime total has its own key (`…:jobs:{pipeline}:dead_lettered`, retention §2), so
deleting an entry from the dead-letter stream no longer lowers the count or reads as a counter reset.
That makes an operator action on the stream safe for Prometheus.

The operator actions that already exist are the failed-job retry and delete (ADR 0012). They are
audited through `internal/audit`, guarded by `requireRole`, `requireCSRF` and `requireCapability`
(ADR 0010, ADR 0014), so a requeue and a purge should follow the same path.

Payloads come from more than one producer, so the stored envelope is the only thing this ADR trusts.
Nothing in the dead-letter stream is rewritten by GoHorizon.

## Decision (proposed)

1. **Two actions, one entry at a time.** `POST /api/v1/native/{application}/{pipeline}/dead/{id}/requeue` and
   `DELETE /api/v1/native/{application}/{pipeline}/dead/{id}`. The application segment names the
   application that owns the pipeline, because a pipeline name is unique only inside one application.
   The list is `GET /api/v1/native/{application}/{pipeline}/dead?limit=&before=`: one page of the stream,
   newest first, with `next_before` as the cursor for the next page. It shows the source id, attempts,
   reason and time of each entry, never its payload, and any signed-in role may read it. No bulk form and no pattern form in this ADR: a bulk
   requeue of many dead jobs is a separate decision, because each handler's idempotency decides whether
   a replay is safe.
2. **Requeue is one script.** It reads the dead entry, adds a new entry to the job stream with only
   the `payload` field, and deletes the dead entry, in one `EVAL`. The new entry's delivery count starts
   at zero, so its attempts start again. A second requeue of the same id finds nothing and does nothing.
   The lifetime count is not changed: it records dead-lettering, not what happened after.
3. **Requeue writes the stored envelope unchanged, and only after it decodes.** Before the script runs,
   the requeue applies the checks the runner applies to a delivery (`Runner.refuseUnrunnable`): the
   handler decodes `payload` with `pkg/jobs.Decode`. An entry that does not decode, or names another
   protocol version, an envelope for another application or pipeline, a handler this build does not
   register, and a payload its handler refuses are each refused with the reason (409), and left where they
   are; the operator purges them or the producer is fixed. The payload is never edited, re-encoded or
   merged with the dead entry's other fields. `source_id`, `attempts` and `reason` stay on the dead
   entry until it is removed, and are written to the audit line (decision 5).
4. **Purge is one script.** It deletes the dead entry by id and changes nothing else. It is the only
   way to shrink the dead-letter stream without trimming it.
5. **Both scripts seed the durable count first.** Both call the existing `deadLetterCountLua(stream,
   count)` in `internal/redis/jobs.go`, with the dead stream as the stream and the `dead_lettered` key as
   the count, before any entry is deleted. On a deployment that predates that key, a purge or requeue
   before the first read would otherwise delete entries the seed would have counted, and the total would
   fall. The test plan includes seed-then-purge on a stream with no count key.
6. **The actor is recorded, and the payload is not.** Each action writes one `audit` line (ADR 0010)
   with the actor, pipeline, the dead entry id, its `source_id`, and for a requeue the new entry id. The
   payload holds customer data (runbook), so it is not written to the log.
7. **Roles and guards.** Requeue and purge both need `operator`, the same role as the failed-job retry
   and delete (ADR 0012). Each route has `requireRole`, `requireCSRF` and `requireCapability`, as those
   routes do. This makes purge no stricter than the existing delete of a failed job, which also removes
   work. The product owner has decided both actions are `operator`.
8. **Capabilities and audit actions.** The capability names are `native_job_requeue` and
   `native_job_purge`, advertised in the capability descriptor (ADR 0014) so the dashboard shows the
   controls only where the service can act. The audit actions are `native-job-requeue` and
   `native-job-purge`, added to `internal/audit`.
9. **Both steps run in one script,** so either both happen or neither does. A script error changes nothing.
10. **A changed entry is not a gone one.** The requeue script compares the stored payload with the one the
    checks above validated. If it changed after it was read, nothing is requeued, and the API answers 409
    saying the entry changed after it was read. An entry that is gone is 404. Both are answered in the
    audit record with their reason. The operator reads the entry again before deciding.

## Consequences

- The runbook's "no replay or purge tool yet" text and the "do not trim or delete the stream" warning
  change once this ships. Until then they stay.
- A requeued job runs again under its handler. Its handler's unique key decides whether repeated work is a
  no-op (runbook). The platform does not guarantee that, and the requeue must not claim it does.
- A requeued job that fails the same way is dead-lettered again after `max_attempts`, with a new entry.
- Purge makes work disappear on purpose. It is recorded like the failed-job delete (ADR 0012).
- `handled` and `discarded` are not changed by either action.

## Approvals needed

| Change | Why it needs approval |
|---|---|
| Purge exists | **Decided by the product owner: yes.** |
| Minimum role for requeue and for purge (decision 7) | **Decided by the product owner: `operator` for both.** |
| Two new public routes, two capability names and two audit actions | Public API, capability descriptor (ADR 0014) and audit vocabulary (ADR 0010). |
| UI or CLI for the actions | Decided by the product owner: the dashboard's Dead letters screen, gated on the descriptor. The API serves scripts. |

## Open questions

- Should dead-lettered jobs ever expire, and after how long? (Product; retention §8.)
- Does a requeue need a reason field, and is it stored or only logged? (Product.)
- Is a bulk requeue wanted after the single-entry form has been used in practice? (Product, later ADR.)
