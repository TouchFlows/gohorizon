package supervisor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/redis"
)

type fakeStreamMeter map[string]func() (redis.JobStreamDepth, error)

func (f fakeStreamMeter) JobStreamDepth(_ context.Context, pipeline string) (redis.JobStreamDepth, error) {
	return f[pipeline]()
}

func streamApp() *config.Application {
	return &config.Application{ID: "connect", Supervisors: []config.Supervisor{
		{ID: "pool", Queues: []string{"galera"}},
		{ID: "galera-1", Stream: "galera", SystemdUnit: "galera-1.service"},
		{ID: "galera-2", Stream: "galera", SystemdUnit: "galera-2.service"},
		{ID: "consumer", Stream: "talkwalker", SystemdUnit: "consumer.service"},
	}}
}

// In production a galera queue and a galera stream exist side by side, and two units read the stream.
func TestStreamsAreWatchedOnceAndKeptOutOfTheQueueSample(t *testing.T) {
	streams := watchedStreams(streamApp())
	if len(streams) != 2 || streams[0].Pipeline != "galera" || streams[1].Pipeline != "talkwalker" {
		t.Fatalf("streams = %+v; want galera and talkwalker once each", streams)
	}
	if want := []string{"galera-1", "galera-2"}; !reflect.DeepEqual(streams[0].Supervisors, want) {
		t.Errorf("galera supervisors = %v, want %v", streams[0].Supervisors, want)
	}
	if queues := configuredQueues(streamApp()); !reflect.DeepEqual(queues, []string{"galera"}) {
		t.Errorf("sampled queues = %v; want the pool's queue only", queues)
	}
}

func TestStreamSampleKeepsOneBlipThenReportsTheFailureThenRecovers(t *testing.T) {
	oldest := time.Unix(1763599400, 0)
	good := func() (redis.JobStreamDepth, error) {
		return redis.JobStreamDepth{Unread: 3, Pending: 1, OldestUnreadAt: oldest}, nil
	}
	bad := func() (redis.JobStreamDepth, error) { return redis.JobStreamDepth{}, errors.New("connection refused") }
	missing := func() (redis.JobStreamDepth, error) { return redis.JobStreamDepth{}, redis.ErrNoJobStream }

	meter := fakeStreamMeter{"galera": missing, "talkwalker": good}
	s := &Service{log: slog.New(slog.NewTextHandler(io.Discard, nil)), streams: watchedStreams(streamApp()), streamMeter: meter}

	s.sampleStreams(context.Background())
	galera, talkwalker := s.streams[0], s.streams[1]
	if galera.Depth != nil || galera.Error == "" {
		t.Errorf("a stream that does not exist = %+v; want its error at once and no depth", galera)
	}
	if talkwalker.Depth == nil || talkwalker.Depth.Unread != 3 || talkwalker.Depth.OldestUnreadAt != oldest.Unix() || talkwalker.Depth.OldestPendingAt != 0 {
		t.Fatalf("talkwalker = %+v; one stream's failure must not cost the other its reading", talkwalker)
	}

	meter["talkwalker"] = bad
	s.sampleStreams(context.Background())
	if row := s.streams[1]; row.Depth == nil || row.Error != "" || row.FailedReads != 1 {
		t.Errorf("after one failure = %+v; want the last reading kept", row)
	}
	s.sampleStreams(context.Background())
	if row := s.streams[1]; row.Depth != nil || row.Error == "" || row.FailedReads != 2 || row.LastSuccessAt == 0 {
		t.Errorf("after two failures = %+v; want the reason, no depth and the last success's date", row)
	}
	meter["talkwalker"] = good
	s.sampleStreams(context.Background())
	if row := s.streams[1]; row.Depth == nil || row.Error != "" || row.FailedReads != 0 {
		t.Errorf("after recovery = %+v", row)
	}
}
