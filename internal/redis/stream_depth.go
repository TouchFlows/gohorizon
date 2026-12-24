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

// ErrNoJobStream and ErrNoJobsGroup say that a watched job stream has nothing to measure. They are errors
// and not zeros: a mistyped name reads exactly like this, and a zero would report it as a healthy stream.
var (
	ErrNoJobStream = errors.New("the job stream does not exist: nothing was ever published to it, or its name is wrong")
	ErrNoJobsGroup = errors.New("the job stream has no workers consumer group: no worker has ever read it")
)

// JobStreamDepth is one reading of a job stream that a worker outside this process consumes. A job counts
// as unread until a consumer receives it, and as pending from then until it is acknowledged.
type JobStreamDepth struct {
	// Unread is exact when it is zero. Otherwise it is the stream's length less the pending entries, so it
	// also counts finished entries a consumer acknowledged but did not delete; the ages below do not.
	Unread  int
	Pending int
	// OldestUnreadAt and OldestPendingAt are when the oldest job of each kind was published, zero when
	// there is none.
	OldestUnreadAt  time.Time
	OldestPendingAt time.Time
	// DeadLetters is what the dead-letter stream holds now; DeadLettered is the lifetime count.
	DeadLetters  int
	DeadLettered int
}

// jobStreamDepthScript reads one stream in one step, so its counts and ages describe the same moment. It
// writes nothing, and it returns counts and entry ids only: a payload never leaves Redis for a measurement.
//
// The group's own lag is not used: the contract deletes acknowledged entries, and Redis stops keeping lag
// exact once entries are deleted. The lifetime count is not seeded here as deadLetteredCountScript does, because
// a measurement must not write; a missing count reads as the stream's length, which is what seeding would store.
var jobStreamDepthScript = goredis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then
	return {'no-stream'}
end
local last
for _, group in ipairs(redis.call('XINFO', 'GROUPS', KEYS[1])) do
	local fields = {}
	for i = 1, #group, 2 do
		fields[group[i]] = group[i + 1]
	end
	if fields['name'] == ARGV[1] then
		last = fields['last-delivered-id']
	end
end
if not last then
	return {'no-group'}
end
local pending = redis.call('XPENDING', KEYS[1], ARGV[1])
local nextUnread = redis.call('XRANGE', KEYS[1], '(' .. last, '+', 'COUNT', 1)
local unread, unreadID = 0, ''
if #nextUnread > 0 then
	unread = math.max(redis.call('XLEN', KEYS[1]) - pending[1], 1)
	unreadID = nextUnread[1][1]
end
local dead = redis.call('XLEN', KEYS[2])
return {'ok', tostring(unread), unreadID, tostring(pending[1]), pending[2] or '',
	tostring(dead), redis.call('GET', KEYS[3]) or tostring(dead)}
`)

// JobStreamDepth measures one pipeline's job stream, read by the consumer group the wire contract names.
func (c *Client) JobStreamDepth(ctx context.Context, pipeline string) (JobStreamDepth, error) {
	stream, err := c.keys.Jobs(pipeline)
	if err != nil {
		return JobStreamDepth{}, err
	}
	group, err := c.keys.JobsGroup(pipeline)
	if err != nil {
		return JobStreamDepth{}, err
	}
	dead, err := c.keys.JobsDead(pipeline)
	if err != nil {
		return JobStreamDepth{}, err
	}
	deadLettered, err := c.keys.JobsDeadLettered(pipeline)
	if err != nil {
		return JobStreamDepth{}, err
	}
	reply, err := jobStreamDepthScript.Run(ctx, c.rdb, []string{stream, dead, deadLettered}, group).StringSlice()
	if err != nil {
		return JobStreamDepth{}, fmt.Errorf("measure %s: %w", stream, err)
	}
	depth, err := parseJobStreamDepth(reply)
	if err != nil {
		return JobStreamDepth{}, fmt.Errorf("measure %s: %w", stream, err)
	}
	return depth, nil
}

func parseJobStreamDepth(reply []string) (JobStreamDepth, error) {
	switch {
	case len(reply) == 1 && reply[0] == "no-stream":
		return JobStreamDepth{}, ErrNoJobStream
	case len(reply) == 1 && reply[0] == "no-group":
		return JobStreamDepth{}, ErrNoJobsGroup
	case len(reply) != 7 || reply[0] != "ok":
		return JobStreamDepth{}, fmt.Errorf("unexpected reply with %d fields", len(reply))
	}
	var depth JobStreamDepth
	for _, field := range []struct {
		raw  string
		into *int
	}{
		{reply[1], &depth.Unread},
		{reply[3], &depth.Pending},
		{reply[5], &depth.DeadLetters},
		{reply[6], &depth.DeadLettered},
	} {
		count, err := strconv.Atoi(field.raw)
		if err != nil {
			return JobStreamDepth{}, fmt.Errorf("count %q is not a number", field.raw)
		}
		*field.into = count
	}
	var err error
	if depth.OldestUnreadAt, err = entryTime(reply[2]); err != nil {
		return JobStreamDepth{}, err
	}
	if depth.OldestPendingAt, err = entryTime(reply[4]); err != nil {
		return JobStreamDepth{}, err
	}
	return depth, nil
}

// entryTime is when an entry was published: Redis puts the unix milliseconds first in an id it generates,
// and every producer of the contract lets it. An empty id is no entry.
func entryTime(id string) (time.Time, error) {
	if id == "" {
		return time.Time{}, nil
	}
	millis, _, _ := strings.Cut(id, "-")
	at, err := strconv.ParseInt(millis, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("entry id %q does not start with unix milliseconds", id)
	}
	return time.UnixMilli(at), nil
}
