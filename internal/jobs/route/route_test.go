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
type deadResult struct {
	result      redis.JobResult
	maxAttempts int
	reason      string
	category    string
}

// fakeStreams records what the router did. enqueueErr makes every copy fail, so the entry must stay pending;
// ackErr makes every acknowledgement fail, so a copied entry stays pending for redelivery.
type fakeStreams struct {
	enqueued    []enqueued
	acked       []string
	deadLetters []string
	enqueueErr  error
	ackErr      error
	ackOutcome  string
	ackResults  []redis.JobResult
	deadResults []deadResult
	pending     int
	readErr     error
	readBlockAt int
	readCalls   int
	messages    [][]redis.StreamMessage
	enqueueHook func(ctx context.Context) error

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
	if len(f.messages) > 0 {
		batch := f.messages[0]
		f.messages = f.messages[1:]
		return batch, nil
	}
	return nil, nil
}
func (f *fakeStreams) ClaimJobsGroup(context.Context, string, string, string, time.Duration, int64) ([]redis.StreamMessage, error) {
	return nil, nil
}
func (f *fakeStreams) PendingJobs(context.Context, string, string) (int, error) {
	return f.pending, nil
}
func (f *fakeStreams) AckJobs(_ context.Context, _, _, outcome string, results ...redis.JobResult) (int, error) {
	if f.ackErr != nil {
		return 0, f.ackErr
	}
	f.ackOutcome = outcome
	f.ackResults = append(f.ackResults, results...)
	for _, result := range results {
		f.acked = append(f.acked, result.EntryID)
	}
	return len(results), nil
}
func (f *fakeStreams) DeadLetterJob(_ context.Context, _, _ string, result redis.JobResult, maxAttempts int, reason, category, payload string) (bool, error) {
	if maxAttempts != 1 || category != unroutableCategory {
		return false, errors.New("router dead-lettered with the wrong attempt limit or category")
	}
	f.deadLetters = append(f.deadLetters, result.EntryID)
	f.deadResults = append(f.deadResults, deadResult{result: result, maxAttempts: maxAttempts, reason: reason, category: category})
	return true, nil
}
func (f *fakeStreams) EnqueueJob(ctx context.Context, pipeline, payload string) (string, error) {
	if f.enqueueHook != nil {
		if err := f.enqueueHook(ctx); err != nil {
			return "", err
		}
	}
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
	if streams.ackOutcome != redis.ResultRouted {
		t.Errorf("ack outcome = %q, want %q", streams.ackOutcome, redis.ResultRouted)
	}
	want := redis.JobResult{EntryID: "5-0", JobID: "job-1", IdempotencyKey: "key-1"}
	if len(streams.ackResults) != 1 || streams.ackResults[0] != want {
		t.Errorf("ack results = %+v, want %+v", streams.ackResults, want)
	}
}

func TestRouteDeadLettersWhatItCannotRoute(t *testing.T) {
	cases := map[string]struct {
		message redis.StreamMessage
		want    redis.JobResult
	}{
		"no payload field":  {redis.StreamMessage{ID: "1-0", Fields: map[string]string{}}, redis.JobResult{EntryID: "1-0"}},
		"not json":          {redis.StreamMessage{ID: "2-0", Fields: map[string]string{"payload": `{"job_id":`}}, redis.JobResult{EntryID: "2-0"}},
		"unknown handler":   {redis.StreamMessage{ID: "3-0", Fields: map[string]string{"payload": envelopeJSON(t, "nobody.handles.this", "touchflows-connect")}}, redis.JobResult{EntryID: "3-0", JobID: "job-1", IdempotencyKey: "key-1"}},
		"other application": {redis.StreamMessage{ID: "4-0", Fields: map[string]string{"payload": envelopeJSON(t, "talkwalker.messages", "someone-else")}}, redis.JobResult{EntryID: "4-0", JobID: "job-1", IdempotencyKey: "key-1"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			streams := &fakeStreams{}
			router, err := New(streams, testSpec())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			router.route(context.Background(), tc.message)
			if len(streams.enqueued) != 0 || len(streams.acked) != 0 {
				t.Fatalf("enqueued %v and acked %v, want neither", streams.enqueued, streams.acked)
			}
			if len(streams.deadLetters) != 1 || streams.deadLetters[0] != tc.message.ID {
				t.Fatalf("dead-lettered = %v, want %s", streams.deadLetters, tc.message.ID)
			}
			if len(streams.deadResults) != 1 || streams.deadResults[0].result != tc.want {
				t.Errorf("dead-letter result = %+v, want %+v", streams.deadResults, tc.want)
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

// TestAnInFlightRouteFinishesAfterStop pins the stop's first guarantee: an entry whose copy has
// started when the service stops gets the shutdown grace to finish its copy and acknowledgement,
// instead of being abandoned halfway through and copied a second time on the next claim.
func TestAnInFlightRouteFinishesAfterStop(t *testing.T) {
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	started := make(chan struct{})
	release := make(chan struct{})
	streams := &fakeStreams{
		messages: [][]redis.StreamMessage{{{ID: "1-0", Fields: map[string]string{"payload": payload}}}},
		enqueueHook: func(ctx context.Context) error {
			close(started)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	spec := testSpec()
	spec.ShutdownGrace = time.Second
	router, err := New(streams, spec)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- router.Run(runCtx) }()
	<-started
	cancel()

	select {
	case <-done:
		t.Fatal("Run returned before the in-flight route finished")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(streams.acked) != 1 || streams.acked[0] != "1-0" || streams.ackOutcome != redis.ResultRouted {
		t.Errorf("acked = %v (outcome %q), want 1-0 acknowledged as routed", streams.acked, streams.ackOutcome)
	}
}

// TestStopBoundsARouteThatDoesNotFinish pins the other half of the bound: an in-flight route whose
// Redis call does not answer ends with the grace's deadline, so a stop cannot hang on it. The
// entry stays pending for the next router to claim.
func TestStopBoundsARouteThatDoesNotFinish(t *testing.T) {
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	started := make(chan struct{})
	hookErr := make(chan error, 1)
	streams := &fakeStreams{
		messages: [][]redis.StreamMessage{{{ID: "1-0", Fields: map[string]string{"payload": payload}}}},
		enqueueHook: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			hookErr <- ctx.Err()
			return ctx.Err()
		},
	}
	spec := testSpec()
	spec.ShutdownGrace = 30 * time.Millisecond
	router, err := New(streams, spec)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- router.Run(runCtx) }()
	<-started
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the shutdown grace")
	}
	if err := <-hookErr; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("in-flight copy context error = %v, want the shutdown grace deadline", err)
	}
	if len(streams.acked) != 0 {
		t.Errorf("acked = %v, want none: the unfinished entry stays pending", streams.acked)
	}
}

// TestStopLeavesTheRestOfABatchUnrouted checks that cancelling the loop between entries starts no
// more of them: the remaining entries of a batch stay pending and are claimed on the next run.
func TestStopLeavesTheRestOfABatchUnrouted(t *testing.T) {
	payload := envelopeJSON(t, "talkwalker.messages", "touchflows-connect")
	runCtx, cancel := context.WithCancel(context.Background())
	streams := &fakeStreams{
		messages: [][]redis.StreamMessage{{
			{ID: "1-0", Fields: map[string]string{"payload": payload}},
			{ID: "2-0", Fields: map[string]string{"payload": payload}},
		}},
	}
	first := 0
	streams.enqueueHook = func(context.Context) error {
		first++
		if first == 1 {
			cancel()
		}
		return nil
	}
	router, err := New(streams, testSpec())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := router.Run(runCtx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(streams.enqueued) != 1 || len(streams.acked) != 1 || streams.acked[0] != "1-0" {
		t.Errorf("enqueued %d, acked %v; want only the first entry of the batch routed", len(streams.enqueued), streams.acked)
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
	unroutable := envelopeJSON(t, "talkwalker.unknown", "touchflows-connect")
	if _, err := client.EnqueueJob(ctx, "ingest", unroutable); err != nil {
		t.Fatalf("enqueue unroutable: %v", err)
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
	pending, err := client.PendingJobs(ctx, "ingest", testSpec().Group)
	if err != nil {
		t.Fatalf("pending source: %v", err)
	}
	if pending != 0 {
		t.Errorf("source pending = %d, want 0: both entries were handled or dead-lettered", pending)
	}
	dead, err := client.DeadJobs(ctx, "ingest", "", 10)
	if err != nil {
		t.Fatalf("dead jobs: %v", err)
	}
	if len(dead) != 1 || dead[0].Category != "unroutable" {
		t.Fatalf("dead jobs = %+v, want the one unroutable entry on the source", dead)
	}
}
