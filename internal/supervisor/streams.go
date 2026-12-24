package supervisor

import (
	"context"
	"time"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/errtext"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/redis"
)

// streamReadTimeout bounds one stream's reading. The loop runs beside the report, so it holds no scrape.
const streamReadTimeout = 2 * time.Second

// streamMeter is what a watched stream is measured through. redis.Client implements it.
type streamMeter interface {
	JobStreamDepth(ctx context.Context, pipeline string) (redis.JobStreamDepth, error)
}

// watchedStreams lists each job stream the watched units consume, once: two units may read one stream.
func watchedStreams(app *config.Application) []health.Stream {
	at := map[string]int{}
	var streams []health.Stream
	for _, sup := range app.Supervisors {
		if sup.Stream == "" {
			continue
		}
		i, seen := at[sup.Stream]
		if !seen {
			i = len(streams)
			at[sup.Stream] = i
			streams = append(streams, health.Stream{Application: app.ID, Pipeline: sup.Stream})
		}
		streams[i].Supervisors = append(streams[i].Supervisors, sup.ID)
	}
	return streams
}

// streamLoop measures the watched streams on the queue sample's interval. It is a loop of its own, so a
// stream that cannot be read never costs the Laravel queues their sample, or the other way round
// (docs/adr/0022).
func (s *Service) streamLoop(ctx context.Context) {
	if len(s.streams) == 0 {
		return
	}
	s.sampleStreams(ctx)
	ticker := time.NewTicker(s.queueInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sampleStreams(ctx)
		}
	}
}

func (s *Service) sampleStreams(ctx context.Context) {
	for i := range s.streams {
		readCtx, cancel := context.WithTimeout(ctx, streamReadTimeout)
		depth, err := s.streamMeter.JobStreamDepth(readCtx, s.streams[i].Pipeline)
		cancel()
		if ctx.Err() != nil {
			return
		}

		s.mu.Lock()
		before := s.streams[i]
		after := streamRow(before, depth, err, time.Now())
		s.streams[i] = after
		s.mu.Unlock()

		switch {
		case after.Error != "" && after.Error != before.Error:
			s.log.Warn("job stream cannot be measured", "pipeline", after.Pipeline, "error", err)
		case after.Error == "" && before.Error != "":
			s.log.Info("job stream measurement recovered", "pipeline", after.Pipeline)
		}
	}
}

// streamRow is a stream's next row. One failed reading keeps the last good one, dated as it is;
// queueFailureThreshold of them, or a first reading that fails, replace it with the reason, the same rule
// the queue sample follows (docs/adr/0014).
func streamRow(last health.Stream, depth redis.JobStreamDepth, err error, now time.Time) health.Stream {
	row := health.Stream{Application: last.Application, Pipeline: last.Pipeline, Supervisors: last.Supervisors}
	if err != nil {
		failures := last.FailedReads + 1
		if last.Depth != nil && failures < queueFailureThreshold {
			last.FailedReads = failures
			return last
		}
		row.FailedReads = failures
		row.LastSuccessAt = last.LastSuccessAt
		row.Error = errtext.Clip(err.Error())
		return row
	}
	row.LastSuccessAt = now.Unix()
	row.Depth = &health.StreamDepth{
		Unread:          depth.Unread,
		Pending:         depth.Pending,
		OldestUnreadAt:  unixSeconds(depth.OldestUnreadAt),
		OldestPendingAt: unixSeconds(depth.OldestPendingAt),
		DeadLetters:     depth.DeadLetters,
		DeadLettered:    depth.DeadLettered,
	}
	return row
}
