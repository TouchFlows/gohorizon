package jobs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
)

// DeadStream is the dead-letter store surface shared by runners and routers. Both read entries
// from a pipeline's dead-letter stream, so the listing and action rules live in one place.
type DeadStream interface {
	DeadLetterBacklog(ctx context.Context, pipeline string) (int, error)
	DeadJobPayload(ctx context.Context, pipeline, id string) (payload, sourceID string, found bool, err error)
	RequeueDeadJob(ctx context.Context, pipeline, id, payload string) (requeued string, moved bool, err error)
	PurgeDeadJob(ctx context.Context, pipeline, id string) (bool, error)
	DeadJobs(ctx context.Context, pipeline, before string, count int64) ([]redis.DeadEntry, error)
}

// DeadLetterBacklog reads how many entries wait in one pipeline's dead-letter stream now.
func DeadLetterBacklog(ctx context.Context, streams DeadStream, pipeline string) (int, error) {
	return streams.DeadLetterBacklog(ctx, pipeline)
}

// ListDeadJobs reads one page of a pipeline's dead-letter stream, newest first, after the entry
// before names when it is set. It reads one entry more than the page holds, so a full page knows
// whether another follows without a second read.
func ListDeadJobs(ctx context.Context, streams DeadStream, pipeline, before string, limit int) (DeadJobsPage, error) {
	if limit < 1 || limit > MaxDeadJobsLimit {
		return DeadJobsPage{}, fmt.Errorf("dead-letter page size %d is outside 1 to %d", limit, MaxDeadJobsLimit)
	}
	entries, err := streams.DeadJobs(ctx, pipeline, before, int64(limit)+1)
	if err != nil {
		return DeadJobsPage{}, err
	}
	var page DeadJobsPage
	if len(entries) > limit {
		entries = entries[:limit]
		page.NextBefore = entries[limit-1].ID
	}
	page.Jobs = make([]DeadJob, 0, len(entries))
	for _, entry := range entries {
		page.Jobs = append(page.Jobs, DeadJob{
			ID:       entry.ID,
			SourceID: entry.SourceID,
			Attempts: entry.Attempts,
			Category: entry.Category,
			DeadAt:   deadAt(entry.ID),
		})
	}
	return page, nil
}

// RequeueDeadJob moves one dead-lettered entry back to its job stream after refuse approves the
// stored payload. It returns the new entry's id and the id the entry had on the job stream.
func RequeueDeadJob(ctx context.Context, streams DeadStream, pipeline, id string, refuse func(string) error) (requeued, sourceID string, err error) {
	payload, sourceID, found, err := streams.DeadJobPayload(ctx, pipeline, id)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", ErrDeadJobNotFound
	}
	if refuse != nil {
		if err := refuse(payload); err != nil {
			return "", "", err
		}
	}
	requeued, moved, err := streams.RequeueDeadJob(ctx, pipeline, id, payload)
	if errors.Is(err, redis.ErrDeadJobChanged) {
		return "", "", ErrDeadJobChanged
	}
	if err != nil {
		return "", "", err
	}
	if !moved {
		return "", "", ErrDeadJobNotFound
	}
	return requeued, sourceID, nil
}

// PurgeDeadJob removes one dead-lettered entry from a pipeline's dead-letter stream.
func PurgeDeadJob(ctx context.Context, streams DeadStream, pipeline, id string) error {
	removed, err := streams.PurgeDeadJob(ctx, pipeline, id)
	if err != nil {
		return err
	}
	if !removed {
		return ErrDeadJobNotFound
	}
	return nil
}

// deadAt is the time a stream id was written: the id leads with its milliseconds. An id it cannot read
// gives the zero time rather than failing a page that is otherwise good.
func deadAt(id string) time.Time {
	millis, _, _ := strings.Cut(id, "-")
	ms, err := strconv.ParseInt(millis, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
