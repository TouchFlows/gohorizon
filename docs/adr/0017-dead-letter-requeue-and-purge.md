# ADR 0017 — Operator requeue and purge of dead-lettered native jobs

**Status:** proposed. Not accepted. The product owner must decide who may act, and whether a purge
is allowed at all, before the code is written. Implements step 3 of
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
audited through `internal/audit` and guarded by `requireRole` (ADR 0010), so a requeue and a purge
should follow the same path.

## Decision (proposed)

1. **Two actions, one entry at a time.** `POST /api/v1/native/{pipeline}/dead/{id}/requeue` and
   `DELETE /api/v1/native/{pipeline}/dead/{id}`. No bulk form and no pattern form in this ADR: a bulk
   requeue of many dead jobs is a separate decision, because each handler's idempotency decides whether
   a replay is safe.
2. **Requeue is one script.** It reads the dead entry, adds the same payload to the job stream as a new
   entry, and deletes the dead entry, in one `EVAL`. The new entry's delivery count starts at zero, so
   its attempts start again. A second requeue of the same id finds nothing and does nothing.
   The lifetime count is not changed: it records dead-lettering, not what happened after.
3. **Purge is one script.** It deletes the dead entry by id and changes nothing else. It is the only
   way to shrink the dead-letter stream without trimming it.
4. **Both scripts seed the durable count first.** On a deployment that predates the
   `dead_lettered` key, the count is seeded from the stream's length before any entry is deleted.
   Without this, a purge or requeue before the first read would delete entries the seed would have
   counted, and the total would fall.
5. **The actor is recorded, and the payload is not.** Each action writes one `audit` line
   (ADR 0010) with the actor, pipeline, entry id and `source_id`, and for a requeue the new entry id.
   The payload holds customer data (runbook), so it is not written to the log.
6. **Roles.** Requeue needs `operator`. Purge needs `administrator`, because it is the only action
   that loses work. Both are `requireRole` on the route, as the failed-job actions are. This is a
   proposal: the product owner decides the minimum role for each.
7. **Audit actions** are `native-job-requeue` and `native-job-purge`, added to `internal/audit`.
8. **Failure is reported, not guessed.** A missing id answers not-found. A requeue whose add succeeds
   and whose delete does not is impossible inside one script; if the script errors, nothing changed.

## Consequences

- The runbook's "no replay or purge tool yet" text and the "do not trim or delete the stream" warning
  change once this ships. Until then they stay.
- A requeued job runs again under its handler. Its handler's unique key decides whether repeated work is a
  no-op (runbook). The platform does not guarantee that, and the requeue must not claim it does.
- A requeued job that fails the same way is dead-lettered again after `max_attempts`, with a new entry.
- Purge makes work disappear on purpose. That is the reason it needs the highest role and a record.
- `handled` and `discarded` are not changed by either action.

## Approvals needed

| Change | Why it needs approval |
|---|---|
| Who may requeue and who may purge (decision 6) | Product decision on operator authority. |
| Whether purge exists at all | Purge loses work. If the product owner says no, only requeue ships. |
| Two new public routes and two audit actions | Public API and audit vocabulary (ADR 0012, 0010). |
| UI or CLI for the actions | Left open by retention §3; needs a decision before code. |

## Open questions

- Should dead-lettered jobs ever expire, and after how long? (Product; retention §8.)
- Does a requeue need a reason field, and is it stored or only logged? (Product.)
- Is a bulk requeue wanted after the single-entry form has been used in practice? (Product, later ADR.)
