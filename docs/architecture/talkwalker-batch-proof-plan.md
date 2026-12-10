# Talkwalker batch proof: plan

**Status: plan approved by the product owner (P0). Nothing here is implemented yet.**
Each later phase in §8 still waits for its own approval. Decisions 3 and 4 in §6 are decided; decision 2 is open.

Related: [open-core-design.md](open-core-design.md) §10 (job contract), [job-wire-contract.md](job-wire-contract.md),
[dead-letter-retention.md](dead-letter-retention.md).

## 1. Purpose

The bots app (`/mnt/projects/touchflows.com/bots`, NestJS) captures Discord messages and feeds them to Talkwalker
through BullMQ. It is the first real producer for a multi-application, multi-language control plane. This proof
moves one hop of that pipeline onto GoHorizon, and the Talkwalker upload runs in a Go handler:

- The bots gateway publishes each captured Discord message to GoHorizon. The publisher is Node.js, and it is the
  first Node.js producer (design §7, phase 6).
- A Go handler assembles the messages into Talkwalker batches, per customer, and uploads them.
- The result is compared with the BullMQ path for the same window.

The proof has to show the control plane is useful, not just that it can move bytes. So it must show three things:
the same messages reach Talkwalker, nothing is posted twice, and a failure ends up as a visible dead letter
rather than a silent loss.

## 2. What exists today

All references are to `/mnt/projects/touchflows.com/bots` at its current `HEAD` (`cbdc58b`). Its working tree has
uncommitted changes that this plan does not depend on.

| Step | Where | What it does |
|---|---|---|
| Capture | `src/bots/discord/gateway/discord.bot.gateway.ts:141` | Adds the message to BullMQ (`DISCORD_CAPTURE_JOB`). |
| Rules and document | `src/connectors/talkwalker/processors/talkwalker.discord.upserts.processor.ts:257` | Builds the Talkwalker document and stores `JSON.stringify({ upsert })` in the `body` column. Rows start in `created` (state 0). |
| Topic filter | same file, `shouldDrop` | Drops messages no topic of the project would accept, before a row exists. |
| Batch selection | `src/connectors/talkwalker/services/talkwalker.batch.service.ts` | Polls every 500 ms. Selects up to 100 `created` rows, oldest first. Sends a partial batch once the oldest row is 120 s old. |
| Claim | same file | A conditional `UPDATE` from `created` to `processing`, with a `requestId`. Only rows still `created` are claimed. |
| Enqueue | same file | One BullMQ job per batch, whose body is `[` + bodies joined by `,\n` + `]`. Rows go back to `created` if the enqueue fails. |
| Upload | `src/connectors/talkwalker/processors/talkwalker.upserts.processor.ts` | Gzips the body and POSTs it to `baseUrl/project?annotate=sentiment&access_token=…`. |
| Result | same file | Sets each row to processed, retry, or failed from its per-document status. |
| Recovery | `batch.constants.ts` | Requeues `processing` claims older than 30 minutes. Fails captures older than 7 days. |

Constants (`src/connectors/talkwalker/constants/batch.constants.ts`): `BATCH_UPSERTS_SIZE = 100`,
`PARTIAL_BATCH_FLUSH_SECONDS = 120`, `MAX_UPSERT_ATTEMPTS = 3`, `UPSERT_PROCESSING_STALE_MINUTES = 30`,
`UPSERT_DEAD_LETTER_DAYS = 7`.

Response handling the Go handler must reproduce, from `talkwalker.upserts.processor.ts`:

| Talkwalker answer | Current treatment |
|---|---|
| HTTP 408, 429, or 5xx | Transient. The batch is retried. |
| Other non-2xx | Batch failed as `http-rejected`. |
| HTTP 403 with status 11, or a 2xx with status 10 or 11 | Project refused. The project is deactivated and the batch failed. |
| Body not JSON, or no status code | Transient. |
| Per-document status 2 ("search execution exception") | Retryable, up to 3 attempts. |
| Per-document "not match any topic" | Recorded as a topic miss. |
| Other per-document error | Failed. |

**Observed, not measured here.** The product owner reports that Talkwalker has never refused a batch while batches
stayed under 100 entries. This plan uses that as the working limit (§4.3). It has not been checked against
Talkwalker's documentation or against document sizes.

## 3. Decisions

### 3.1 Document formatting stays in NestJS

The producer builds the Talkwalker document, as it does now. GoHorizon never sees the Discord model.

Reasons:

- The mapping depends on Discord entities, embeds, attachments, custom fields, the rules engine, and the topic filter.
  Moving it to Go would be a second implementation of that mapping, and it would drift from the live one.
- It keeps GoHorizon domain-agnostic. The producer owns the document, and the control plane owns delivery.
- The batch wrapper (`[…]`), gzip, and the upload are transport, so they move to Go.

What the Go handler still needs is Talkwalker's protocol: the response codes in §2 and the batch shape. That belongs
in one connector package, not in the runner.

### 3.2 GoHorizon owns batching, upload, response handling, and retry

These move from the DB state machine into GoHorizon:

- Claim and no double posting across processes: consumer groups and pending entries.
- Per-document verdicts: per-envelope outcomes (§5.1).
- Stale-claim recovery: pending reclaim.
- Partial-batch flush: a size and max-wait assembler.

The DB state machine's table is not carried over. Its durable batch state is the stream itself.

### 3.3 Idempotency comes from Talkwalker

Wire contract §10.6 says there is no submission-level deduplication, so a retry after a lost acknowledgement can
deliver the same message twice. Talkwalker's upsert is idempotent by URL (reported by the product owner, to be
observed once, §6 item 2). A redelivered message therefore updates the document it already created, and
the connector needs no dedupe ledger for correctness.

The bots code's guards (skip a row that is `processing`, skip an unchanged body) still save requests and rate-limit
budget. The Go handler may keep an equivalent check, but it is an optimisation, not a correctness requirement.

## 4. Batching

### 4.1 Keying

One pipeline per customer, `talkwalker-<customer>`. A batch is always one customer's messages, so the pipeline is the
batching key and no envelope needs to carry the project to the assembler.

### 4.2 Consumer shape

Batches need one consumer per pipeline. With several consumers in a group, one consumer could hold part of a batch
while another holds the rest, so ordering and flush timing would break. The runner's concurrency for a batch pipeline
is therefore one, and throughput comes from more pipelines, not more consumers.

### 4.3 Sizes

- **Maximum batch: 100 entries**, the working limit from §2.
- **Proof batch: 3 entries per customer**, configurable. Small batches make every flush visible in a short run.
- **Partial flush: 120 s**, matching the current window. A batch that is not full goes out once its oldest message has
  waited that long.

### 4.4 Envelope size

Each envelope carries one message and must stay under the 1 MiB `MaxPayloadBytes` limit (`pkg/jobs`). A batch is
never one envelope. It exists only in the handler's memory, as the joined body of at most 100 documents.

### 4.5 Timing against the claim window

The runner reclaims an unacknowledged entry after `ClaimIdle` (5 minutes by default, `internal/jobs/runner.go`). A
batch that is still uploading must not be reclaimed. So the upload timeout must be shorter than `ClaimIdle`, and the
handler must not hold an entry longer than one upload.

## 5. Runner and contract changes

### 5.1 A batch primitive

Today the runner calls a handler once per envelope and acknowledges each one. A batch needs:

- A batch handler that receives up to N envelopes at once.
- A flush when N is reached, or after the max wait, whichever is first.
- A per-envelope outcome: **ack**, **retry**, **discard** (a permanent rejection), or **dead-letter** (retries
  exhausted).

Option A (recommended): add a batch handler type to `pkg/jobs`. The runner leases a batch, calls the handler once,
and acks, retries or dead-letters each envelope by its outcome. Existing handlers are unchanged.

Option B: the handler buffers envelopes in memory and holds their acks. This breaks the pending model. An entry held
past `ClaimIdle` is reclaimed by another consumer and posted twice. Not recommended.

Option A is a public API change, so it needs approval (design §3).

### 5.2 A permanent-rejection outcome

The 7-day rule ("a capture older than this would land in a client's listening project as a historical post") and a
per-document refusal both need "discard, do not retry". Today only the runner can discard, and only for envelope or
schema failures. The batch primitive in §5.1 provides this as an outcome.

### 5.3 Where the work counts

The stream records handled and discarded entries. Per-document outcomes must be counted the same way the BullMQ path
counts them, so the comparison in §7 is like for like.

## 6. Open decisions

1. **Upload timeout and ClaimIdle.** Decided: the Go connector's HTTP timeout is 60 seconds, against
   `DefaultClaimIdle` of 5 minutes, so an upload cannot still be in flight when its entry is reclaimed. `ClaimIdle`
   stays at the default. The bots app's current upload sets no timeout of its own (`nestjs-fetch` has none), so its
   behaviour is not bounded by this decision; that path is replaced at P6.
2. **Talkwalker upsert semantics.** Observed once; not yet repeated. The product owner reports the upsert is
   idempotent by URL. On 2026-12-09 one test URL was upserted three times to Gameloft's listening project, with
   `provider: test` and a body of `warplanetonline`: the same document twice, then once more with a changed title. All
   three returned `OK`. A search for that URL, made about 60 seconds later, returned a total of 1. Limits of this
   observation: one URL, one count, read before indexing had necessarily settled, and the title change was not
   checked. Before P5, recount the same URL, check whether the title updated, and repeat with a second URL on a
   throwaway project. An earlier attempt on Sachin's project returned HTTP 403, status 13 for every post, so it
   created nothing.

   **Repeat, same day.** The same URL was posted once more with a new title (`repeat check: title four`), with the
   same provider and body. The count stayed at 1, read 60 seconds later, and the stored title became the new one. So
   a later upsert updates the existing document rather than adding one. The repeat is on the same URL and project, so
   the second-URL check on a throwaway project is still required before P5. The production rows named in the
   discussion (`connect_discordbots` on ns3038) were not reachable from here and were not used.

   **Second URL, same day.** A new URL was posted twice to Gameloft's listening project, with `provider: test` and body
   `warplanetonline`, the second post with a different title. The count was 1, read 60 seconds later, and the stored
   title was the second post's. This meets the second-URL requirement except that it ran on Gameloft's project, not a
   throwaway one. Sachin's project returns HTTP 403, status 13 for uploads with the token on file, so it could not be
   used. A throwaway project with write access is still wanted before P5.
3. **Access tokens. Decided:** read-only access to the bots table. The Go connector reads each project's `baseUrl`
   and `accessToken` from it. Ops provisions the read-only account, and the credential is not committed.
4. **Project refusals. Decided:** yes. GoHorizon reports a refusal to Nest through the HTTP API, because deactivation
   is a product action in Nest.
5. **Ledger.** Not needed for correctness (§3.3). Drop it unless the repeat check in item 2 fails.
6. **Document sizes.** Measured on 2026-12-10 from the local `connect_bots` copy of `talkwalker_upsert` (28,086 rows,
   aggregates only). Body per row: median 656 bytes, p90 750, p99 1,004, max 5,378; 242 rows over 1 KB, 15 over 2 KB,
   1 over 4 KB. A 100-row batch of bodies: average 66 KB, max 76 KB, against the 1 MiB envelope. A 3-row proof batch:
   average 2 KB, max 6.8 KB. The stored body already carries the `{upsert: …}` wrapper (`talkwalker.discord.upserts.
   processor.ts:257). The request is `[` + the bodies joined by `,\n` + `]` (`talkwalker.batch.service.ts:156`), and it
   is gzipped. Measured on the same copy: a 100-row request averages 66 KB raw and 8.7 KB gzipped (max 76 KB and
   12.9 KB); a 3-row request averages 2.0 KB raw and 0.7 KB gzipped (max 6.8 KB and 2.6 KB). Not yet measured:
   production's own rows on ns3038, which this copy may not match. The reported "never refused under 100" says nothing
   about bytes.

   **Talkwalker's published limits (checked 2026-12-10).** The requirements, create-document and Docs API overview pages
   state no maximum request body size, no documents per batch, no single-document size, and no gzip rule. They state
   a rate limit of 120 calls per minute per endpoint, counted per call, not per document. A batch with failed
   operations returns HTTP 200 with status code 49 in the body, so the connector must read each document's result.
   The product owner reports the limit as 120 per curl session, and that parallel requests on one access token are
   allowed. The owner also reports that Discord bots' logs on ns3038 show several upserts with different
   remaining-limit values. Checked on 2026-12-10: no log file on ns3038 records a remaining-limit value, so the logs
   do not show it. A test burst (ten parallel calls on one token, Gameloft's test project, `provider: test`) returned
   `X-RateLimit-Limit: 120, 120;w=60;comment="project"`, with `X-RateLimit-Remaining` between 117 and 119 and
   `X-RateLimit-Reset: 38`. So the header counts calls per project per 60-second window, shared across parallel
   calls, which matches neither the per-session reading nor the per-endpoint one. The remaining values came back out
   of order, so other traffic on the project may share the counter. A 100-entry batch counts as one call, so the
   window allows 12,000 documents a minute per project if the batch ceiling holds.
   The batch ceiling of 100 entries is from the product owner's experience, not a published figure.
7. **Payload retention.** Decided: dead-lettered Talkwalker payloads are kept for 7 days, matching the bots app's
   `UPSERT_DEAD_LETTER_DAYS`. Dead-lettered entries keep their payload in the dead-letter stream, and nothing trims
   them automatically today (`docs/architecture/dead-letter-retention.md`, §3). That document rejects automatic age
   trimming as a default, so the 7-day purge needs an explicit exception and a mechanism, not just a number. Until it
   exists, the operator purge under ADR 0017 is the only way to remove them. Projects that do not store bodies
   (`STORE_TALKWALKER_UPSERT`) need the same purge in GoHorizon.
8. **Node.js SDK location.** Inside the gohorizon repo (`sdk/node`), or in the bots repo. Recommended: gohorizon, so
   the wire contract stays in one place.

## 7. Acceptance criteria

The proof passes when all of these hold over one run window:

1. **Same messages.** The count of messages stored by the BullMQ path and by GoHorizon match for each customer.
2. **No duplicate documents.** Each Discord message maps to one document at Talkwalker, counted by URL. Upload
   requests may repeat, because redelivery is allowed, but the document count must not.
3. **Failures are visible.** Injected Talkwalker failures (a transient 503, a 429, and a per-document status 2) are
   retried, and the ones that exhaust their attempts appear in the dead-letter stream with a category.
4. **No loss across restarts.** Killing the Go handler mid-batch loses no message. After restart, each one is posted
   once.
5. **Partial flush.** A quiet customer's single message is posted within the 120 s window.
6. **Refusals.** An injected project refusal stops that customer's batches and is reported (§6, item 4).

## 8. Phases

Each phase waits for approval.

| Phase | Work | Changes behaviour or public API? |
|---|---|---|
| P0 | Approve this plan and §6 decisions 3 and 4 | No. Approved; decisions 3 and 4 recorded in §6 |
| P1 | Repeat the upsert idempotency check on a throwaway project (§6, item 2). Document sizes measured on the local copy, wrapped and gzipped, and Talkwalker's published limits checked (§6, item 6) | No |
| P2 | Node.js producer SDK, with the same envelope tests as the PHP publisher (design §10.9 step D) | New SDK |
| P3 | Batch primitive in `pkg/jobs` and the runner, with its tests (§5.1) | Public API |
| P4 | Go Talkwalker connector: batch assembly, gzip, response classification, ledger, against a fake Talkwalker server | New package |
| P5 | Bots gateway publishes behind a flag, default off. Run both paths for one window and compare (§7) | Bots only |
| P6 | Cutover | Not in scope |

P5 needs a dependency in the bots repo (a Redis client for publishing). Per the working agreement, that is a
separate approval.

## 9. What this does not do

- It does not replace the rules engine, the topic filter, or the Talkwalker document mapping.
- It does not move the BullMQ path off. Both run in parallel until P6.
- It does not change the envelope, the `pkg/jobs` handler contract, or the runner's current behaviour until P3 is
  approved.
