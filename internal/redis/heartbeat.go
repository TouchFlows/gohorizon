package redis

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Heartbeat is the key an external pipeline's worker writes to say it is alive: the worker sets it to
// the current time in unix milliseconds, and GoHorizon reads it into the health report. GoHorizon does
// not start or stop an external pipeline's worker, so this key is the only way it can see one
// (docs/architecture/php-task-routing.md). An external process named in configuration is started by
// GoHorizon, but its heartbeat is written and read the same way. The key sits beside the coordination keys of its application
// and environment, so a worker of another install cannot write it.
//
// A worker writes it with a plain SET and an expiry it chooses; the key layout is
// gohorizon:{application}:{environment}:coord:heartbeat:{pipeline}, and a worker that cannot import this
// package builds the same string.
func (k Keys) Heartbeat(pipeline string) (string, error) {
	if !segmentRE.MatchString(pipeline) {
		return "", fmt.Errorf("pipeline %q must match %s", pipeline, segmentRE)
	}
	return k.Coordinates() + "heartbeat:" + pipeline, nil
}

// WorkerHeartbeat reads the last heartbeat of an external pipeline's worker. found is false when no
// heartbeat is held, which is a worker that never started or whose key expired.
func (c *Client) WorkerHeartbeat(ctx context.Context, pipeline string) (at time.Time, found bool, err error) {
	key, err := c.keys.Heartbeat(pipeline)
	if err != nil {
		return time.Time{}, false, err
	}
	raw, err := c.rdb.Get(ctx, key).Result()
	if errors.Is(err, goredis.Nil) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read heartbeat %s: %w", key, err)
	}
	millis, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("heartbeat %s holds %q, not unix milliseconds", key, raw)
	}
	return time.UnixMilli(millis), true, nil
}
