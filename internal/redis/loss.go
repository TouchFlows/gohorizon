package redis

import (
	"context"
	"fmt"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// LossRecord is the durable memory of ownership losses for one application: how many the
// supervisor lock has recorded, when the last one was and why, and how many times the supervisor
// has been launched. It is the half of a lock loss that outlives the process which suffered it —
// every in-memory sample of that loss is reset by the restart that follows, which is why the record
// lives here (docs/adr/0004).
//
// Starts is beside the losses because both answer the same question after the fact: a loop of
// short lives leaves no scrape of its own, so the launch count is a fact the process records rather
// than one a monitor infers from the start instant changing (docs/adr/0014).
type LossRecord struct {
	Count  int
	LastAt time.Time
	Reason string
	Starts int
}

// recordLossScript increments the count and stamps the instant in one round trip, so two
// instances reporting at once cannot leave a count without the instant it belongs to.
var recordLossScript = goredis.NewScript(`
local count = redis.call('HINCRBY', KEYS[1], 'count', 1)
redis.call('HSET', KEYS[1], 'at', ARGV[1], 'reason', ARGV[2])
return count
`)

// RecordSupervisorLockLoss stores one loss and returns the new total. The record has no TTL: a loss
// that expired would be a loss the next instance cannot report, and it is one small hash per
// application/environment rather than a growing log.
func (c *Client) RecordSupervisorLockLoss(ctx context.Context, at time.Time, reason string) (int, error) {
	count, err := recordLossScript.Run(ctx, c.rdb, []string{c.keys.SupervisorLockLoss()},
		at.Unix(), reason).Int64()
	if err != nil {
		return 0, fmt.Errorf("record supervisor lock loss: %w", err)
	}
	return int(count), nil
}

// RecordSupervisorStart counts one launch and returns the new total. It is written before the lock
// is attempted, because a launch that never acquires the lock is exactly the fast exit a restart
// loop is made of: counting only the launches that own the pool would miss the loop this exists to
// count (docs/adr/0014). Like the loss record it has no TTL.
func (c *Client) RecordSupervisorStart(ctx context.Context) (int, error) {
	starts, err := c.rdb.HIncrBy(ctx, c.keys.SupervisorLockLoss(), "starts", 1).Result()
	if err != nil {
		return 0, fmt.Errorf("record supervisor start: %w", err)
	}
	return int(starts), nil
}

// SupervisorLockLoss reads the record, zero for a deployment that has never lost the lock: a
// missing record is not an error, it is the state of every deployment before its first loss.
func (c *Client) SupervisorLockLoss(ctx context.Context) (LossRecord, error) {
	values, err := c.rdb.HMGet(ctx, c.keys.SupervisorLockLoss(), "count", "at", "reason", "starts").Result()
	if err != nil {
		return LossRecord{}, fmt.Errorf("read supervisor lock loss: %w", err)
	}
	record := LossRecord{}
	if len(values) != 4 {
		return record, nil
	}
	if count, ok := values[0].(string); ok {
		if parsed, parseErr := strconv.Atoi(count); parseErr == nil {
			record.Count = parsed
		}
	}
	if at, ok := values[1].(string); ok {
		if seconds, parseErr := strconv.ParseInt(at, 10, 64); parseErr == nil && seconds > 0 {
			record.LastAt = time.Unix(seconds, 0)
		}
	}
	if reason, ok := values[2].(string); ok {
		record.Reason = reason
	}
	if starts, ok := values[3].(string); ok {
		if parsed, parseErr := strconv.Atoi(starts); parseErr == nil {
			record.Starts = parsed
		}
	}
	return record, nil
}
