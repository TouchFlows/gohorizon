package redis

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// The job transport (docs/adr/0015). It is a stream per pipeline with one consumer group, so
// an entry no consumer acknowledged is visible as pending and can be claimed again: at-least-once
// delivery, with the application's unique key making the repeat harmless.

// Persistence is the part of the server's own configuration the job transport depends on. A
// telemetry entry is an observation and can be lost; a job is work that has not run yet, and
// nothing recreates it, so the stream it waits in has to survive a restart of Redis
// (docs/adr/0015 item 4).
type Persistence struct {
	AOFEnabled      bool
	MaxMemoryPolicy string
}

// RequireForJobs refuses a server whose durability cannot be trusted with a job stream. The
// message names the INFO field and the fix, because the operator reading it is holding the
// Redis configuration at the same time.
func (p Persistence) RequireForJobs() error {
	var problems []string
	if !p.AOFEnabled {
		problems = append(problems, "INFO persistence reports aof_enabled:0, so a published job is lost when Redis restarts; enable appendonly (appendonly yes, then CONFIG REWRITE)")
	}
	if strings.HasPrefix(p.MaxMemoryPolicy, "allkeys-") || strings.HasPrefix(p.MaxMemoryPolicy, "volatile-") {
		problems = append(problems, fmt.Sprintf("maxmemory_policy is %q, which may evict a job stream before it is executed; use noeviction", p.MaxMemoryPolicy))
	}
	if len(problems) > 0 {
		return fmt.Errorf("the jobs runtime refuses to start: %s (docs/adr/0015)", strings.Join(problems, "; "))
	}
	return nil
}

// JobPersistence reads the two INFO sections the guard needs. INFO is answered by every Redis
// and by Valkey, so no CONFIG permission is required of the service's user.
func (c *Client) JobPersistence(ctx context.Context) (Persistence, error) {
	persistenceInfo, err := c.rdb.Info(ctx, "persistence").Result()
	if err != nil {
		return Persistence{}, fmt.Errorf("read INFO persistence: %w", err)
	}
	memoryInfo, err := c.rdb.Info(ctx, "memory").Result()
	if err != nil {
		return Persistence{}, fmt.Errorf("read INFO memory: %w", err)
	}
	return ParsePersistence(persistenceInfo, memoryInfo), nil
}

// ParsePersistence reads the two INFO answers. It tolerates an answer without the fields —
// an empty section reads as AOF off, which the guard refuses rather than assumes.
func ParsePersistence(persistenceInfo, memoryInfo string) Persistence {
	persistence := infoFields(persistenceInfo)
	memory := infoFields(memoryInfo)
	return Persistence{
		AOFEnabled:      persistence["aof_enabled"] == "1",
		MaxMemoryPolicy: memory["maxmemory_policy"],
	}
}

// infoFields turns an INFO answer into its key/value lines. Values may contain colons (a
// human-readable timestamp does), so only the first separator counts.
func infoFields(info string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields[name] = value
	}
	return fields
}

// The outcomes a result entry records (job-wire-contract.md §12).
const (
	// ResultHandled is a delivery whose handler returned nil and whose acknowledgement succeeded.
	ResultHandled = "handled"
	// ResultDiscarded is a delivery the runner acknowledged without running: no redelivery could fix it.
	ResultDiscarded = "discarded"
	// ResultDeadLettered is a delivery moved to the dead-letter stream after its attempts were used.
	ResultDeadLettered = "dead_lettered"
	// ResultRouted is a source entry the router copied to its target pipeline and acknowledged.
	ResultRouted = "routed"
)

// JobResult identifies the entry that completed, with the fields the producer joins on. The store
// writes the outcome, attempts, reason and finish time with the acknowledgement or dead-letter in
// one step, so a completed entry has exactly one result (job-wire-contract.md §12).
type JobResult struct {
	EntryID        string
	JobID          string
	IdempotencyKey string
}

// countScript acknowledges entries of one pipeline, counts them and appends one result per entry
// in the same step, so a crash between the steps cannot leave work gone and uncounted or without a
// result. It is one script for both counters, the discarded count and the handled one. The count
// key's type is checked before any ack, so a key an operator overwrote rejects the whole script
// with nothing acknowledged; a wrong-typed results key does the same. The count and the result
// follow the ack's own answer: an entry that is no longer pending was completed by the step that
// acknowledged it, so a repeat reads the total and appends nothing instead of raising both.
var countScript = goredis.NewScript(`
local kind = redis.call('TYPE', KEYS[2]).ok
if kind ~= 'none' and kind ~= 'string' then
	return redis.error_reply('the count key ' .. KEYS[2] .. ' holds a ' .. kind)
end
local resultsKind = redis.call('TYPE', KEYS[3]).ok
if resultsKind ~= 'none' and resultsKind ~= 'stream' then
	return redis.error_reply('the results key ' .. KEYS[3] .. ' holds a ' .. resultsKind)
end
local finished = redis.call('TIME')[1]
for i = 2, #ARGV, 5 do
	local id = ARGV[i]
	local pending = redis.call('XPENDING', KEYS[1], ARGV[1], id, id, 1)
	local acked = redis.call('XACK', KEYS[1], ARGV[1], id)
	if acked > 0 then
		local attempts = '0'
		if #pending > 0 then
			attempts = tostring(pending[1][4])
		end
		redis.call('XDEL', KEYS[1], id)
		redis.call('INCR', KEYS[2])
		redis.call('XADD', KEYS[3], '*', 'job_id', ARGV[i + 1], 'idempotency_key', ARGV[i + 2], 'outcome', ARGV[i + 3], 'attempts', attempts, 'reason', ARGV[i + 4], 'finished_at', finished)
	end
end
local current = redis.call('GET', KEYS[2])
return tonumber(current) or 0
`)

// DiscardJobs acknowledges one entry this runner cannot route, counts it and appends its result,
// returning the new total. The record has no TTL, like the lock loss record: a count that expired
// is a discard the next instance cannot report, and it is one integer per pipeline rather than a
// growing log. A script that fails acknowledges nothing, so the entry stays pending and is
// delivered again.
func (c *Client) DiscardJobs(ctx context.Context, pipeline, group string, result JobResult, reason string) (int, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return 0, err
	}
	discarded, err := c.keys.JobsDiscarded(pipeline)
	if err != nil {
		return 0, err
	}
	resultsKey, err := c.keys.JobsResults(pipeline)
	if err != nil {
		return 0, err
	}
	count, err := countScript.Run(ctx, c.rdb, []string{stream, discarded, resultsKey}, group, result.EntryID, result.JobID, result.IdempotencyKey, ResultDiscarded, reason).Int64()
	if err != nil {
		return 0, fmt.Errorf("discard job %s from %s: %w", result.EntryID, stream, err)
	}
	return int(count), nil
}

// AckJobs acknowledges entries after their handler returned and counts them in the same step,
// appending one result per entry, returning the new total: a crash between the steps cannot lose a
// handled job or its result, and a retried delivery whose first acknowledgement failed is counted
// and recorded once, by the one that succeeded. An entry that is never acknowledged stays pending
// and is claimed again, so only work whose write has returned is acknowledged. The outcome is
// ResultHandled for a runner and ResultRouted for a router's copy acknowledgement.
func (c *Client) AckJobs(ctx context.Context, pipeline, group, outcome string, results ...JobResult) (int, error) {
	if len(results) == 0 {
		return 0, nil
	}
	if outcome != ResultHandled && outcome != ResultRouted {
		return 0, fmt.Errorf("ack outcome %q is neither %q nor %q", outcome, ResultHandled, ResultRouted)
	}
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return 0, err
	}
	handled, err := c.keys.JobsHandled(pipeline)
	if err != nil {
		return 0, err
	}
	resultsKey, err := c.keys.JobsResults(pipeline)
	if err != nil {
		return 0, err
	}
	args := make([]any, 1, 1+len(results)*5)
	args[0] = group
	for _, result := range results {
		args = append(args, result.EntryID, result.JobID, result.IdempotencyKey, outcome, "")
	}
	count, err := countScript.Run(ctx, c.rdb, []string{stream, handled, resultsKey}, args...).Int64()
	if err != nil {
		return 0, fmt.Errorf("ack %d entries in group %q of %s: %w", len(results), group, stream, err)
	}
	return int(count), nil
}

// HandledJobs reads one pipeline's handled count, zero for a deployment that has never
// handled one: a missing key is not an error, it is the state before the first handled job.
func (c *Client) HandledJobs(ctx context.Context, pipeline string) (int, error) {
	key, err := c.keys.JobsHandled(pipeline)
	if err != nil {
		return 0, err
	}
	count, err := c.rdb.Get(ctx, key).Int()
	if errors.Is(err, goredis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read handled jobs on %s: %w", key, err)
	}
	return count, nil
}

// DiscardedJobs reads one pipeline's discarded count, zero for a deployment that has never
// discarded: a missing key is not an error, it is the state before the first discard.
func (c *Client) DiscardedJobs(ctx context.Context, pipeline string) (int, error) {
	key, err := c.keys.JobsDiscarded(pipeline)
	if err != nil {
		return 0, err
	}
	count, err := c.rdb.Get(ctx, key).Int()
	if errors.Is(err, goredis.Nil) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read discarded jobs on %s: %w", key, err)
	}
	return count, nil
}

// EnsureJobsGroup creates the consumer group that reads one pipeline's job stream, and the
// stream itself when it does not exist yet. An existing group is not an error, so a restarted
// runner resumes the entries it has not acknowledged.
func (c *Client) EnsureJobsGroup(ctx context.Context, pipeline, group string) error {
	if group == "" {
		return errors.New("consumer group must not be empty")
	}
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return err
	}
	err = c.rdb.XGroupCreateMkStream(ctx, stream, group, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		return fmt.Errorf("create consumer group %q on %s: %w", group, stream, err)
	}
	return nil
}

// ReadJobsGroup reads at most count entries for one consumer. id is ">" for entries no
// consumer has seen; "0" replays this consumer's own pending entries. A negative block
// returns immediately; zero blocks until an entry arrives.
func (c *Client) ReadJobsGroup(ctx context.Context, pipeline, group, consumer, id string, count int64, block time.Duration) ([]StreamMessage, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return nil, err
	}
	streams, err := c.rdb.XReadGroup(ctx, &goredis.XReadGroupArgs{
		Group:    group,
		Consumer: consumer,
		Streams:  []string{stream, id},
		Count:    count,
		Block:    block,
	}).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read group %q from %s: %w", group, stream, err)
	}

	var messages []StreamMessage
	for _, batch := range streams {
		messages = append(messages, streamMessages(batch.Messages)...)
	}
	return messages, nil
}

// ClaimJobsGroup takes over entries that have been pending longer than minIdle, whoever
// delivered them: that is how work left by a runner that stopped, or by a consumer that read
// an entry and died before acknowledging it, is retried instead of waiting forever. Entries
// claimed here belong to this consumer afterwards, so the same ack applies.
func (c *Client) ClaimJobsGroup(ctx context.Context, pipeline, group, consumer string, minIdle time.Duration, count int64) ([]StreamMessage, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return nil, err
	}
	if minIdle < 0 {
		return nil, fmt.Errorf("claim idle must be zero or positive, got %s", minIdle)
	}
	// "0-0" starts at the first pending entry: with a small count the claim walks the pending
	// list rather than skipping any. An empty list answers with no messages, not an error.
	messages, _, err := c.rdb.XAutoClaim(ctx, &goredis.XAutoClaimArgs{
		Stream:   stream,
		Group:    group,
		Consumer: consumer,
		MinIdle:  minIdle,
		Start:    "0-0",
		Count:    count,
	}).Result()
	if err != nil {
		return nil, fmt.Errorf("claim pending entries of group %q on %s: %w", group, stream, err)
	}
	return streamMessages(messages), nil
}

// PipelineReaderCount returns how many consumers have read one pipeline's job stream across its
// consumer groups. A stream or group that does not exist yet counts as zero readers, not an error:
// that is the state a route target is in before its worker has ever started.
func (c *Client) PipelineReaderCount(ctx context.Context, pipeline string) (int, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return 0, err
	}
	groups, err := c.rdb.XInfoGroups(ctx, stream).Result()
	if err != nil {
		if errors.Is(err, goredis.Nil) || strings.Contains(err.Error(), "no such key") {
			return 0, nil
		}
		return 0, fmt.Errorf("read consumer groups of %s: %w", stream, err)
	}
	readers := 0
	for _, group := range groups {
		consumers, err := c.rdb.XInfoConsumers(ctx, stream, group.Name).Result()
		if err != nil {
			return 0, fmt.Errorf("read consumers of group %q on %s: %w", group.Name, stream, err)
		}
		readers += len(consumers)
	}
	return readers, nil
}

// PendingJobs reports how many entries of one pipeline's stream are pending for its group now:
// entries a consumer read and did not acknowledge. A missing stream or group is an error, because
// the router has not created them yet and no count exists to report.
func (c *Client) PendingJobs(ctx context.Context, pipeline, group string) (int, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return 0, err
	}
	pending, err := c.rdb.XPending(ctx, stream, group).Result()
	if err != nil {
		return 0, fmt.Errorf("read pending entries of group %q on %s: %w", group, stream, err)
	}
	return int(pending.Count), nil
}

// maxDeadLetterReasonBytes bounds the reason a dead-lettered entry carries. The reason is a
// handler's error text, which a handler does not bound, and a dead-letter entry should stay the
// size of the job it records.
const maxDeadLetterReasonBytes = 1024

// deadLetterCountLua makes the durable dead-letter count exist before it is read or moved. A
// deployment that dead-lettered before the count existed has its entries in the stream alone, so
// the first read or move seeds the count from the stream's length, once. The count's type is
// checked first, like countScript's: a key an operator overwrote fails the script, it is not
// silently replaced. The arguments are the Lua expressions that name the stream and the count in
// the calling script's KEYS.
func deadLetterCountLua(stream, count string) string {
	return `
local kind = redis.call('TYPE', ` + count + `).ok
if kind ~= 'none' and kind ~= 'string' then
	return redis.error_reply('the count key ' .. ` + count + ` .. ' holds a ' .. kind)
end
if redis.call('EXISTS', ` + count + `) == 0 then
	redis.call('SET', ` + count + `, redis.call('XLEN', ` + stream + `))
end
`
}

// deadLetterScript copies an entry to the dead-letter stream, counts it and acknowledges it, only
// when the entry is still pending for this group and has been delivered at least max_attempts
// times. The delivery count is read inside the script, so the decision and the copy see the same
// state: a crash cannot leave the job acknowledged but not copied, and a retry cannot copy it
// twice. An entry that is not pending was already acknowledged, and nothing is copied. The count
// is seeded before the copy, so a missing count takes its value from the stream as it was.
var deadLetterScript = goredis.NewScript(deadLetterLua)

// deadLetterLua is the contract's dead-letter script (docs/architecture/contract/dead-letter.lua). The
// test in this package fails if the two texts differ.
const deadLetterLua = `-- Dead-letter script of the job wire contract, protocol v1 (job-wire-contract.md section 6).
-- Every consumer of a pipeline's job stream runs this exact text when it dead-letters an entry, so the copy, the
-- count, the result and the acknowledgement happen in one atomic step. A test in internal/redis fails if the Go
-- runtime's copy of this script differs from this file.
--
-- KEYS[1] job stream               gohorizon:{application}:{environment}:jobs:{pipeline}
-- KEYS[2] dead-letter stream       gohorizon:{application}:{environment}:jobs:{pipeline}:dead
-- KEYS[3] dead-letter count        gohorizon:{application}:{environment}:jobs:{pipeline}:dead_lettered
-- KEYS[4] results stream           gohorizon:{application}:{environment}:jobs:{pipeline}:results
-- ARGV[1] consumer group           the job stream key with ":workers" appended
-- ARGV[2] entry id                 the stream entry id being dead-lettered
-- ARGV[3] max_attempts             the envelope's limits.max_attempts, positive
-- ARGV[4] reason                   human-readable cause
-- ARGV[5] category                 failure category
-- ARGV[6] payload                  the envelope JSON, copied unchanged
-- ARGV[7] job_id                   the envelope's job_id, empty when the entry did not decode
-- ARGV[8] idempotency_key          the envelope's idempotency_key, empty when the entry did not decode
--
-- Returns 1 when the entry was dead-lettered. Returns 0 when it is no longer pending for the group, or has attempts
-- left. A retry after a lost reply therefore copies nothing twice and appends no second result.

local pending = redis.call('XPENDING', KEYS[1], ARGV[1], ARGV[2], ARGV[2], 1)
if #pending == 0 then
	return 0
end
local attempts = tonumber(pending[1][4])
if attempts < tonumber(ARGV[3]) then
	return 0
end

-- The durable count is seeded from the dead-letter stream the first time it is read, so it equals the entries
-- already dead-lettered rather than starting from zero.
local kind = redis.call('TYPE', KEYS[3]).ok
if kind ~= 'none' and kind ~= 'string' then
	return redis.error_reply('the count key ' .. KEYS[3] .. ' holds a ' .. kind)
end
local resultsKind = redis.call('TYPE', KEYS[4]).ok
if resultsKind ~= 'none' and resultsKind ~= 'stream' then
	return redis.error_reply('the results key ' .. KEYS[4] .. ' holds a ' .. resultsKind)
end
if redis.call('EXISTS', KEYS[3]) == 0 then
	redis.call('SET', KEYS[3], redis.call('XLEN', KEYS[2]))
end

redis.call('XADD', KEYS[2], '*', 'payload', ARGV[6], 'source_id', ARGV[2], 'attempts', tostring(attempts), 'reason', ARGV[4], 'category', ARGV[5])
redis.call('INCR', KEYS[3])
redis.call('XADD', KEYS[4], '*', 'job_id', ARGV[7], 'idempotency_key', ARGV[8], 'outcome', 'dead_lettered', 'attempts', tostring(attempts), 'reason', ARGV[4], 'finished_at', redis.call('TIME')[1])
redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
redis.call('XDEL', KEYS[1], ARGV[2])
return 1
`

// deadLetteredCountScript reads the durable dead-letter count, seeding it first when it does not
// exist yet. KEYS[1] is the dead-letter stream and KEYS[2] the count.
var deadLetteredCountScript = goredis.NewScript(`
` + deadLetterCountLua("KEYS[1]", "KEYS[2]") + `
return tonumber(redis.call('GET', KEYS[2])) or 0
`)

// DeadLetterJob moves one entry to the dead-letter stream and acknowledges it, once it has been
// delivered maxAttempts times, appending its result in the same step (docs/adr/0016). It reports
// whether the entry was dead-lettered: false means the entry has attempts left, or is no longer
// pending, and it stays where it was. maxAttempts must be positive; zero means no limit, and the
// caller must not ask for one.
func (c *Client) DeadLetterJob(ctx context.Context, pipeline, group string, result JobResult, maxAttempts int, reason, category, payload string) (bool, error) {
	if maxAttempts <= 0 {
		return false, fmt.Errorf("dead-lettering needs a positive attempt limit, got %d", maxAttempts)
	}
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return false, err
	}
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return false, err
	}
	deadLettered, err := c.keys.JobsDeadLettered(pipeline)
	if err != nil {
		return false, err
	}
	resultsKey, err := c.keys.JobsResults(pipeline)
	if err != nil {
		return false, err
	}
	if len(reason) > maxDeadLetterReasonBytes {
		reason = reason[:maxDeadLetterReasonBytes]
	}
	moved, err := deadLetterScript.Run(ctx, c.rdb, []string{stream, dead, deadLettered, resultsKey}, group, result.EntryID, maxAttempts, reason, category, payload, result.JobID, result.IdempotencyKey).Int()
	if err != nil {
		return false, fmt.Errorf("dead-letter job %s from %s: %w", result.EntryID, stream, err)
	}
	return moved == 1, nil
}

// DeadLetteredJobs reads how many entries one pipeline has dead-lettered, the lifetime total. It is
// the durable count, not the stream's length: an operator may trim the stream once its entries are
// dealt with, and the total must not fall with them. A pipeline that dead-lettered before the count
// existed is seeded from the stream on this first read; a missing stream is zero.
func (c *Client) DeadLetteredJobs(ctx context.Context, pipeline string) (int, error) {
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return 0, err
	}
	deadLettered, err := c.keys.JobsDeadLettered(pipeline)
	if err != nil {
		return 0, err
	}
	count, err := deadLetteredCountScript.Run(ctx, c.rdb, []string{dead, deadLettered}).Int64()
	if err != nil {
		return 0, fmt.Errorf("read dead-lettered jobs on %s: %w", dead, err)
	}
	return int(count), nil
}

// DeadLetterBacklog reads how many entries are in one pipeline's dead-letter stream now: the
// entries that still wait for a person. It falls when an operator trims the stream, which is why
// it is not the lifetime total. A missing stream is zero.
func (c *Client) DeadLetterBacklog(ctx context.Context, pipeline string) (int, error) {
	key, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return 0, err
	}
	count, err := c.rdb.XLen(ctx, key).Result()
	if err != nil {
		return 0, fmt.Errorf("read the dead-letter backlog on %s: %w", key, err)
	}
	return int(count), nil
}

// ErrDeadJobChanged means the dead-letter entry is still there, but its payload is no longer the one the
// caller validated, so nothing was requeued in its place.
var ErrDeadJobChanged = errors.New("dead job changed since it was read")

// requeueChangedReply is what requeueScript answers when the stored payload is not the one the caller
// validated. The empty reply means the entry is gone.
const requeueChangedReply = "changed"

// requeueScript moves one dead-lettered entry back to the job stream and removes it from the
// dead-letter stream, in one step. The payload the caller validated must still be the stored one: an
// entry that changed is refused with requeueChangedReply, and a gone entry with an empty reply, so
// neither is requeued in its place. The count is seeded before the entry is removed, like the
// dead-letter script's.
var requeueScript = goredis.NewScript(`
local found = redis.call('XRANGE', KEYS[1], ARGV[1], ARGV[1])
if #found == 0 then
	return ''
end
local stored = nil
local fields = found[1][2]
for i = 1, #fields, 2 do
	if fields[i] == 'payload' then
		stored = fields[i + 1]
	end
end
if stored ~= ARGV[2] then
	return 'changed'
end
` + deadLetterCountLua("KEYS[1]", "KEYS[3]") + `
local requeued = redis.call('XADD', KEYS[2], '*', 'payload', ARGV[2])
redis.call('XDEL', KEYS[1], ARGV[1])
return requeued
`)

// purgeScript removes one dead-lettered entry and nothing else. The count is seeded before the
// entry is removed, so a purge on a deployment that predates the count still leaves the total.
var purgeScript = goredis.NewScript(`
` + deadLetterCountLua("KEYS[1]", "KEYS[2]") + `
return redis.call('XDEL', KEYS[1], ARGV[1])
`)

// DeadJobPayload reads one dead-lettered entry as it is stored: its payload, and the id it had on
// the job stream (source_id). found is false when the entry is not in the stream.
func (c *Client) DeadJobPayload(ctx context.Context, pipeline, id string) (payload, sourceID string, found bool, err error) {
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return "", "", false, err
	}
	entries, err := c.rdb.XRange(ctx, dead, id, id).Result()
	if err != nil {
		return "", "", false, fmt.Errorf("read dead job %s from %s: %w", id, dead, err)
	}
	if len(entries) == 0 {
		return "", "", false, nil
	}
	payload, _ = entries[0].Values["payload"].(string)
	sourceID, _ = entries[0].Values["source_id"].(string)
	return payload, sourceID, true, nil
}

// RequeueDeadJob moves one dead-lettered entry back onto the job stream, with the payload it was
// validated against, and returns the new entry's id. It reports false when the entry is gone or
// its payload changed since it was read.
func (c *Client) RequeueDeadJob(ctx context.Context, pipeline, id, payload string) (string, bool, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return "", false, err
	}
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return "", false, err
	}
	lettered, err := c.keys.JobsDeadLettered(pipeline)
	if err != nil {
		return "", false, err
	}
	requeued, err := requeueScript.Run(ctx, c.rdb, []string{dead, stream, lettered}, id, payload).Text()
	if err != nil {
		return "", false, fmt.Errorf("requeue dead job %s from %s: %w", id, dead, err)
	}
	if requeued == requeueChangedReply {
		return "", false, ErrDeadJobChanged
	}
	if requeued == "" {
		return "", false, nil
	}
	return requeued, true, nil
}

// PurgeDeadJob removes one dead-lettered entry and reports whether it was there.
func (c *Client) PurgeDeadJob(ctx context.Context, pipeline, id string) (bool, error) {
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return false, err
	}
	lettered, err := c.keys.JobsDeadLettered(pipeline)
	if err != nil {
		return false, err
	}
	removed, err := purgeScript.Run(ctx, c.rdb, []string{dead, lettered}, id).Int()
	if err != nil {
		return false, fmt.Errorf("purge dead job %s from %s: %w", id, dead, err)
	}
	return removed == 1, nil
}

// DeadEntry is one dead-lettered entry as the listing shows it: its id, the id it had on the job stream,
// how many attempts it used, and the category of the failure that parked it. Its payload is not listed,
// and neither is its reason, which can carry the job's data (docs/adr/0017).
type DeadEntry struct {
	ID       string
	SourceID string
	Attempts int
	Category string
}

// DeadJobs reads up to count dead-lettered entries of one pipeline, newest first. When before is set,
// the read starts after that entry, so a page continues where the last one stopped. A missing stream
// lists nothing.
func (c *Client) DeadJobs(ctx context.Context, pipeline, before string, count int64) ([]DeadEntry, error) {
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return nil, err
	}
	upper := "+"
	if before != "" {
		upper = "(" + before
	}
	entries, err := c.rdb.XRevRangeN(ctx, dead, upper, "-", count).Result()
	if err != nil {
		return nil, fmt.Errorf("read dead jobs on %s: %w", dead, err)
	}
	listed := make([]DeadEntry, 0, len(entries))
	for _, entry := range entries {
		attempts, _ := entry.Values["attempts"].(string)
		used, err := strconv.Atoi(attempts)
		if err != nil {
			return nil, fmt.Errorf("dead job %s on %s has unreadable attempts %q", entry.ID, dead, attempts)
		}
		sourceID, _ := entry.Values["source_id"].(string)
		// An entry written before categories existed has none; the listing says so rather than guessing.
		category, _ := entry.Values["category"].(string)
		if category == "" {
			category = "unrecorded"
		}
		listed = append(listed, DeadEntry{ID: entry.ID, SourceID: sourceID, Attempts: used, Category: category})
	}
	return listed, nil
}

// EnqueueJob appends one envelope to a pipeline's job stream, in the form the Laravel publisher writes. The
// stream is not trimmed: an entry leaves only when a consumer acknowledges it, so a router that moves entries
// between streams never loses one to retention.
func (c *Client) EnqueueJob(ctx context.Context, pipeline, payload string) (string, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return "", err
	}
	id, err := c.rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": payload}}).Result()
	if err != nil {
		return "", fmt.Errorf("enqueue job on %s: %w", stream, err)
	}
	return id, nil
}
