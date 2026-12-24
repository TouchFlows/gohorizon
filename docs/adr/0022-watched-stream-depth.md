# ADR 0022 — A watched unit names the job stream it consumes

**Status:** proposed
**Relates to:** docs/adr/0001 (queue inspection through the adapter), docs/adr/0003 (key ownership), docs/adr/0014
(debounced samples), docs/adr/0015 (job streams), docs/operations/systemd-unit.md

## Context

A supervisor with `systemd_unit` still had to list `queues`. The units taken over in production consume job streams,
so the only name to list was the stream's, and GoHorizon asked Laravel for a queue of that name. That is another key.
It answered zero, whatever the stream held, and `GoHorizonQueueBacklogStale` could not fire for it. It also put the
stream's name in the one inspection call that samples every real queue.

## Decision

1. **`stream` in place of `queues`.** It is accepted only with `systemd_unit`, because GoHorizon launches `queue:work`,
   which does not read a stream. A stream this process reads itself is refused.
2. **Go reads it directly.** Job streams are GoHorizon's own keys (ADR 0003), so ADR 0001 does not apply. One script
   returns counts and entry ids, writes nothing, and never returns a payload.
3. **Ages, not lag.** Consumers delete what they acknowledge, and Redis does not keep a group's `lag` exact after a
   deletion. The first entry after the group's last delivered id is the oldest unread job, the lowest pending id is the
   oldest pending one, and an entry id carries its publication time. The unread count also includes finished
   entries that a consumer did not delete, so the rules compare ages.
4. **A missing stream or group is an error.** It is what a mistyped name looks like, so it is never a zero.
5. **A loop of its own.** A stream that cannot be read does not cost the queues their sample. One failure keeps the last
   reading and two replace it, as in ADR 0014. A backlog does not change the health status.
6. **Dead letters join the existing families,** so the existing rules cover watched streams.

## Rejected

- **`pipelines: external: true`.** It reports a heartbeat, which these consumers do not write, and any pipeline makes
  startup refuse a Redis without persistence. That would stop the queue workers over a stream they do not use.
- **Asking the application.** It would start PHP to read keys GoHorizon owns.

## Not covered

- A producer that stops publishing leaves an empty stream, which measures as healthy.
- The dead letters of a watched stream are counted, not acted on: listing, requeue and purge stay limited to the
  pipelines and route sources this service runs (docs/adr/0017). `docs/runbook.md` says what to do instead.
