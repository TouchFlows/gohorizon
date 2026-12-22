package route

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	jobstore "github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

type enqueued struct{ pipeline, payload string }
type requeuedDead struct{ pipeline, id, payload string }

// fakeStreams records what the router did. enqueueErr makes every copy fail, so the entry must stay pending;
// ackErr makes every acknowledgement fail, so a copied entry stays pending for redelivery.
type fakeStreams struct {
	enqueued    []enqueued
	acked       []string
	deadLetters []string
	enqueueErr  error
	ackErr      error
	pending     int
	readErr     error
	readBlockAt int
	readCalls   int

	deadEntries  []redis.DeadEntry
	deadPayloads map[string]string
	deadSources  map[string]string
	requeuedDead []requeuedDead
	purgedDead   []string
	handled      int
	discarded    int
	deadLettered int
}

func (f *fakeStreams) EnsureJobsGroup(context.Context, string, string) error { return nil }
func (f *fakeStreams) ReadJobsGroup(ctx context.Context, _, _, _, _ string, _ int64, _ time.Duration) ([]redis.StreamMessage, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	f.readCalls++
	if f.readBlockAt > 0 && f.readCalls >= f.readBlockAt {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}
func (f *fakeStreams) ClaimJobsGroup(context.Context, string, string, string, time.Duration, int64) ([]redis.StreamMessage, error) {
	return nil, nil
}
func (f *fakeStreams) PendingJobs(context.Context, string, string) (int, error) {
	return f.pending, nil
}
func (f *fakeStreams) AckJobs(_ context.Context, _, _ string, ids ...string) (int, error) {
	if f.ackErr != nil {
		return 0, f.ackErr
	}
	f.acked = append(f.acked, ids...)
	return len(ids), nil
}
func (f *fakeStreams) DeadLetterJob(_ context.Context, _, _, id string, maxAttempts int, reason, category, payload string) (bool, error) {
	if maxAttempts != 1 || category != unroutableCategory {
		return false, errors.New("router dead-lettered with the wrong attempt limit or category")
	}
	f.deadLetters = append(f.deadLetters, id)
	return true, nil
}
func (f *fakeStreams) EnqueueJob(_ context.Context, pipeline, payload string) (string, error) {
	if f.enqueueErr != nil {
		return "", f.enqueueErr
	}
	f.enqueued = append(f.enqueued, enqueued{pipeline, payload})
	return "1-0", nil
}
func (f *fakeStreams) HandledJobs(context.Context, string) (int, error)   { return f.handled, nil }
func (f *fakeStreams) DiscardedJobs(context.Context, string) (int, error) { return f.discarded, nil }
func (f *fakeStreams) DeadLetteredJobs(context.Context, string) (int, error) {
	return f.deadLettered, nil
}
func (f *fakeStreams) DeadLetterBacklog(context.Context, string) (int, error) {
	return len(f.deadEntries), nil
}
func (f *fakeStreams) DeadJobs(_ context.Context, _ string, before string, count int64) ([]redis.DeadEntry, error) {
	entries := f.deadEntries
	if before != "" {
		for i, entry := range entries {
			if entry.ID == before {
				entries = entries[i+1:]
				break
			}
		}
	}
	if int64(len(entries)) > count {
		entries = entries[:count]
	}
	return entries, nil
}
func (f *fakeStreams) DeadJobPayload(_ context.Context, _ string, id string) (string, string, bool, error) {
	payload, ok := f.deadPayloads[id]
	if !ok {
		return "", "", false, nil
	}
	return payload, f.deadSources[id], true, nil
}
func (f *fakeStreams) RequeueDeadJob(_ context.Context, pipeline, id, payload string) (string, bool, error) {
	f.requeuedDead = append(f.requeuedDead, requeuedDead{pipeline: pipeline, id: id, payload: payload})
	return "1-0", true, nil
}
func (f *fakeStreams) PurgeDeadJob(_ context.Context, _ string, id string) (bool, error) {
	f.purgedDead = append(f.purgedDead, id)
	return true, nil
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testSpec() Spec {
	return Spec{
		Application: "touchflows-connect",
		Source:      "ingest",
		Group:       "gohorizon-router",
		Consumer:    "router-test",
		Routes:      map[string]string{"talkwalker.messages": "talkwalker"},
		Logger:      quietLogger(),
	}
}

func envelopeJSON(t *testing.T, handler, application string) string {
	t.Helper()
	raw, err := json.Marshal(jobs.Envelope{
		ProtocolVersion: 1,
		JobID:           "job-1",
		Application:     application,
		Pipeline:        "ingest",
		Handler:         handler,
		IdempotencyKey:  "key-1",
		Payload:         json.RawMessage(`{"tenant":"acme"}`),
		Limits:          jobs.Limits{TimeoutSeconds: 30, MaxAttempts: 3},
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return string(raw)
}

func TestRouteCopiesThenAcknowledges(t *testing.T) {
	streams := &fakeStreams{}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")

	router.route(context.Background(), redis.StreamMessage{ID: "5-0", Fields: map[string]string{"payload": payload}})

	if len(streams.enqueued) != 1 || streams.enqueued[0].pipeline != "talkwalker" || streams.enqueued[0].payload != payload {
		t.Fatalf("enqueued = %+v, want one copy to talkwalker with the same bytes", streams.enqueued)
	}
	if len(streams.acked) != 1 || streams.acked[0] != "5-0" {
		t.Fatalf("acked = %v, want 5-0", streams.acked)
	}
	if len(streams.deadLetters) != 0 {
		t.Fatalf("dead-lettered = %v, want none", streams.deadLetters)
	}
}

func TestRouteDeadLettersWhatItCannotRoute(t *testing.T) {
	cases := map[string]redis.StreamMessage{
		"no payload field":  {ID: "1-0", Fields: map[string]string{}},
		"not json":          {ID: "2-0", Fields: map[string]string{"payload": `{"job_id":`}},
		"unknown handler":   {ID: "3-0", Fields: map[string]string{"payload": envelopeJSON(t, "nobody.handles.this", "touchflows-connect")}},
		"other application": {ID: "4-0", Fields: map[string]string{"payload": envelopeJSON(t, "talkwalker.messages", "someone-else")}},
	}
	for name, message := range cases {
		t.Run(name, func(t *testing.T) {
			streams := &fakeStreams{}
			router, err := New(streams, testSpec())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			router.route(context.Background(), message)
			if len(streams.enqueued) != 0 || len(streams.acked) != 0 {
				t.Fatalf("enqueued %v and acked %v, want neither", streams.enqueued, streams.acked)
			}
			if len(streams.deadLetters) != 1 || streams.deadLetters[0] != message.ID {
				t.Fatalf("dead-lettered = %v, want %s", streams.deadLetters, message.ID)
			}
		})
	}
}

func TestRouteLeavesAFailedCopyPending(t *testing.T) {
	streams := &fakeStreams{enqueueErr: errors.New("redis is down")}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	router.route(context.Background(), redis.StreamMessage{ID: "6-0", Fields: map[string]string{"payload": envelopeJSON(t, "talkwalker.messages", "touchflows-connect")}})

	if len(streams.acked) != 0 || len(streams.deadLetters) != 0 {
		t.Fatalf("acked %v and dead-lettered %v, want the entry left pending", streams.acked, streams.deadLetters)
	}
}

func TestRouteLeavesACopiedEntryPendingWhenTheAcknowledgementFails(t *testing.T) {
	streams := &fakeStreams{ackErr: errors.New("redis is down")}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")

	router.route(context.Background(), redis.StreamMessage{ID: "7-0", Fields: map[string]string{"payload": payload}})

	if len(streams.enqueued) != 1 || streams.enqueued[0].pipeline != "talkwalker" || streams.enqueued[0].payload != payload {
		t.Fatalf("enqueued = %+v, want one copy to talkwalker with the same bytes", streams.enqueued)
	}
	if len(streams.acked) != 0 {
		t.Fatalf("acked = %v, want none: the source entry stays pending", streams.acked)
	}
	if len(streams.deadLetters) != 0 {
		t.Fatalf("dead-lettered = %v, want none", streams.deadLetters)
	}
}

func TestRouterListsRequeuesAndPurgesSourceDeadLetters(t *testing.T) {
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	streams := &fakeStreams{
		deadEntries:  []redis.DeadEntry{{ID: "1789462200000-0", SourceID: "4-0", Attempts: 1, Category: unroutableCategory}},
		deadPayloads: map[string]string{"1789462200000-0": payload},
		deadSources:  map[string]string{"1789462200000-0": "4-0"},
	}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	page, err := router.ListDeadJobs(ctx, "", 10)
	if err != nil {
		t.Fatalf("ListDeadJobs: %v", err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].ID != "1789462200000-0" || page.Jobs[0].SourceID != "4-0" || page.Jobs[0].Category != unroutableCategory {
		t.Fatalf("page = %+v, want the source dead letter", page)
	}
	if !page.Jobs[0].DeadAt.Equal(time.UnixMilli(1789462200000).UTC()) {
		t.Errorf("dead_at = %v, want the stream id time", page.Jobs[0].DeadAt)
	}

	newID, sourceID, err := router.RequeueDeadJob(ctx, "1789462200000-0")
	if err != nil {
		t.Fatalf("RequeueDeadJob: %v", err)
	}
	if newID != "1-0" || sourceID != "4-0" {
		t.Errorf("RequeueDeadJob = %q, %q; want the new entry and source id", newID, sourceID)
	}
	if len(streams.requeuedDead) != 1 || streams.requeuedDead[0].pipeline != "ingest" || streams.requeuedDead[0].payload != payload {
		t.Errorf("requeued = %+v, want the stored payload back on the source stream", streams.requeuedDead)
	}

	if err := router.PurgeDeadJob(ctx, "1789462200000-0"); err != nil {
		t.Fatalf("PurgeDeadJob: %v", err)
	}
	if len(streams.purgedDead) != 1 || streams.purgedDead[0] != "1789462200000-0" {
		t.Errorf("purged = %v, want the source dead letter", streams.purgedDead)
	}
}

func TestRouterRefusesToRequeueADeadLetterItWouldDeadLetterAgain(t *testing.T) {
	cases := map[string]string{
		"not an envelope":   `{"job_id":`,
		"other application": envelopeJSON(t, "talkwalker.messages", "someone-else"),
		"unknown handler":   envelopeJSON(t, "nobody.handles.this", "touchflows-connect"),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			streams := &fakeStreams{
				deadEntries:  []redis.DeadEntry{{ID: "9-0", SourceID: "4-0", Attempts: 1, Category: unroutableCategory}},
				deadPayloads: map[string]string{"9-0": payload},
				deadSources:  map[string]string{"9-0": "4-0"},
			}
			router, err := New(streams, testSpec())
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			_, _, err = router.RequeueDeadJob(context.Background(), "9-0")
			if !errors.Is(err, jobstore.ErrDeadJobRefused) {
				t.Fatalf("RequeueDeadJob error = %v, want ErrDeadJobRefused", err)
			}
			if len(streams.requeuedDead) != 0 {
				t.Errorf("requeued = %+v, want nothing moved", streams.requeuedDead)
			}
		})
	}
}

func TestRouterStatsReportRunningSuccessAndFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	streams := &fakeStreams{readBlockAt: 2}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- router.Run(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		stats := router.Stats()
		if stats.Running && !stats.LastSuccess.IsZero() && stats.FailedReads == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("router never reported a running loop with a successful read: %+v", stats)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stats := router.Stats(); stats.Running {
		t.Errorf("router stats = %+v, want stopped after Run returned", stats)
	}

	failCtx, cancelFail := context.WithCancel(context.Background())
	broken, err := New(&fakeStreams{readErr: errors.New("redis is down")}, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	failDone := make(chan error, 1)
	go func() { failDone <- broken.Run(failCtx) }()
	deadline = time.Now().Add(2 * time.Second)
	for {
		stats := broken.Stats()
		if stats.Running && stats.FailedReads == 1 && stats.LastError == "redis is down" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("router never reported the failed read: %+v", stats)
		}
		time.Sleep(time.Millisecond)
	}
	cancelFail()
	if err := <-failDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	broken.noteSuccess(time.Now())
	if stats := broken.Stats(); stats.FailedReads != 0 || stats.LastError != "" || stats.LastSuccess.IsZero() {
		t.Errorf("recovered stats = %+v, want the streak and error cleared", stats)
	}
}

func TestRouterPendingJobsReadsTheSourceGroup(t *testing.T) {
	streams := &fakeStreams{pending: 7}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got, err := router.PendingJobs(context.Background())
	if err != nil || got != 7 {
		t.Fatalf("PendingJobs = %d, %v; want 7, nil", got, err)
	}
}

func TestNewRefusesABadSpec(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Spec)
		want   string
	}{
		"no source":          {func(s *Spec) { s.Source = "" }, "source"},
		"no routes":          {func(s *Spec) { s.Routes = nil }, "route"},
		"route to itself":    {func(s *Spec) { s.Routes = map[string]string{"x": "ingest"} }, "loop"},
		"route without name": {func(s *Spec) { s.Routes = map[string]string{"": "talkwalker"} }, "route without"},
		"no application":     {func(s *Spec) { s.Application = "" }, "application"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			tc.mutate(&spec)
			_, err := New(&fakeStreams{}, spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New error = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

// TestRouterAgainstRealRedis needs a Redis or Valkey without a password. It runs only when GOHORIZON_ROUTER_TEST_REDIS
// names one. Each run uses its own environment name, so it never touches another run's streams.
func TestRouterAgainstRealRedis(t *testing.T) {
	address := os.Getenv("GOHORIZON_ROUTER_TEST_REDIS")
	if address == "" {
		t.Skip("set GOHORIZON_ROUTER_TEST_REDIS to a Redis address to run")
	}
	ctx := context.Background()
	keys, err := redis.NewKeys("touchflows-connect", "router-test-"+strings.ReplaceAll(time.Now().UTC().Format("150405.000000"), ".", ""))
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	client, err := redis.Open(ctx, redis.Config{Address: address, DialTimeout: 2 * time.Second}, keys)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer client.Close()

	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	if _, err := client.EnqueueJob(ctx, "ingest", payload); err != nil {
		t.Fatalf("enqueue source: %v", err)
	}

	router, err := New(client, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	if err := router.Run(runCtx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if err := client.EnsureJobsGroup(ctx, "talkwalker", "check"); err != nil {
		t.Fatalf("group on target: %v", err)
	}
	copied, err := client.ReadJobsGroup(ctx, "talkwalker", "check", "check-1", ">", 10, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if len(copied) != 1 || copied[0].Fields["payload"] != payload {
		t.Fatalf("target holds %d entries, want one with the source bytes", len(copied))
	}
}
