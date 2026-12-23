-- Dead-letter script of the job wire contract, protocol v1 (job-wire-contract.md section 6).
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
