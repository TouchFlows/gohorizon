package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gohorizon/gohorizon/pkg/jobs"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
)

// fakeStream stands in for Redis. Reads are served from batches, claims from claimed, and an
// empty read waits like a real blocking read would, so a runner's loop is observable.
type fakeStream struct {
	mu sync.Mutex
	// changeOnRead replaces the stored payload of the next dead entry read, as a concurrent write would.
	changeOnRead string
	ensures      int
	batches      [][]redis.StreamMessage
	claimed      []redis.StreamMessage
	acks         []string
	ackErr       error
	// handled and discarded stand in for the records that outlive the runner: the same fake
	// across two runners is the restart, and each *Err is a Redis that cannot write its step.
	handled    int
	discarded  int
	discardErr error
	// exhausted is what the store answers when an entry has used its attempts; deadLetterErr is a
	// store that cannot run the step. deadLetters records every call the runner made.
	exhausted     bool
	deadLetterErr error
	deadLetters   []deadLetterCall
	// lettered is the dead-letter stream's length: what a restart reads back, and what a move adds to.
	// letteredErr is a store that cannot read it.
	lettered    int
	letteredErr error
	// dead holds the dead-letter entries the native-job actions read, by id. requeued and purged
	// record what those actions removed.
	dead     map[string]deadEntry
	requeued []string
	purged   []string
	// deadList is the dead-letter listing, newest first, as the stream orders it.
	deadList []redis.DeadEntry
	// resultCalls records the results the runner asked the store to append.
	resultCalls []resultCall
}

type deadLetterCall struct {
	id, reason, category, payload string
	maxAttempts                   int
}

type resultCall struct {
	entryID, jobID, idempotencyKey, outcome, reason string
}

func (f *fakeStream) EnsureJobsGroup(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensures++
	return nil
}

func (f *fakeStream) ReadJobsGroup(ctx context.Context, _, _, _, _ string, count int64, block time.Duration) ([]redis.StreamMessage, error) {
	f.mu.Lock()
	if len(f.batches) == 0 {
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(block):
			return nil, nil
		}
	}
	batch := f.batches[0]
	f.batches = f.batches[1:]
	f.mu.Unlock()

	if int64(len(batch)) > count {
		batch = batch[:count]
	}
	return batch, nil
}

func (f *fakeStream) ClaimJobsGroup(context.Context, string, string, string, time.Duration, int64) ([]redis.StreamMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	messages := f.claimed
	f.claimed = nil
	return messages, nil
}

func (f *fakeStream) AckJobs(_ context.Context, _, _, outcome string, results ...redis.JobResult) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ackErr != nil {
		return 0, f.ackErr
	}
	for _, result := range results {
		f.acks = append(f.acks, result.EntryID)
		f.resultCalls = append(f.resultCalls, resultCall{entryID: result.EntryID, jobID: result.JobID, idempotencyKey: result.IdempotencyKey, outcome: outcome})
	}
	f.handled += len(results)
	return f.handled, nil
}

func (f *fakeStream) HandledJobs(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handled, nil
}

func (f *fakeStream) DiscardedJobs(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discarded, nil
}

func (f *fakeStream) DiscardJobs(_ context.Context, _, _ string, result redis.JobResult, reason string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.discardErr != nil {
		return 0, f.discardErr
	}
	f.acks = append(f.acks, result.EntryID)
	f.discarded++
	f.resultCalls = append(f.resultCalls, resultCall{entryID: result.EntryID, jobID: result.JobID, idempotencyKey: result.IdempotencyKey, outcome: redis.ResultDiscarded, reason: reason})
	return f.discarded, nil
}

func (f *fakeStream) DeadLetterJob(_ context.Context, _, _ string, result redis.JobResult, maxAttempts int, reason, category, payload string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deadLetters = append(f.deadLetters, deadLetterCall{id: result.EntryID, maxAttempts: maxAttempts, reason: reason, category: category, payload: payload})
	if f.deadLetterErr != nil {
		return false, f.deadLetterErr
	}
	if f.exhausted {
		f.lettered++
		f.resultCalls = append(f.resultCalls, resultCall{entryID: result.EntryID, jobID: result.JobID, idempotencyKey: result.IdempotencyKey, outcome: redis.ResultDeadLettered, reason: reason})
	}
	return f.exhausted, nil
}

func (f *fakeStream) DeadLetteredJobs(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.letteredErr != nil {
		return 0, f.letteredErr
	}
	return f.lettered, nil
}

// DeadLetterBacklog answers the stream's length. The fake never trims, so it is the lifetime count.
func (f *fakeStream) DeadLetterBacklog(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.letteredErr != nil {
		return 0, f.letteredErr
	}
	return f.lettered, nil
}

func (f *fakeStream) DeadJobs(_ context.Context, _, before string, count int64) ([]redis.DeadEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return deadPage(f.deadList, before, count), nil
}

func (f *fakeStream) DeadJobPayload(_ context.Context, _, id string) (string, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.dead[id]
	if ok && f.changeOnRead != "" {
		f.dead[id] = deadEntry{payload: f.changeOnRead, sourceID: entry.sourceID}
		f.changeOnRead = ""
	}
	return entry.payload, entry.sourceID, ok, nil
}

func (f *fakeStream) RequeueDeadJob(_ context.Context, _, id, payload string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.dead[id]
	if !ok {
		return "", false, nil
	}
	if entry.payload != payload {
		return "", false, redis.ErrDeadJobChanged
	}
	delete(f.dead, id)
	f.requeued = append(f.requeued, id)
	return "requeued-" + id, true, nil
}

func (f *fakeStream) PurgeDeadJob(_ context.Context, _, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.dead[id]
	delete(f.dead, id)
	if ok {
		f.purged = append(f.purged, id)
	}
	return ok, nil
}

func (f *fakeStream) deadLettered() []deadLetterCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]deadLetterCall(nil), f.deadLetters...)
}

func (f *fakeStream) acked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.acks...)
}

func (f *fakeStream) results() []resultCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resultCall(nil), f.resultCalls...)
}

func message(t *testing.T, envelope jobs.Envelope) redis.StreamMessage {
	t.Helper()
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return redis.StreamMessage{ID: envelope.JobID, Fields: map[string]string{"payload": string(body)}}
}

func runnerFor(t *testing.T, streams Stream, handlers map[string]jobs.Handler) *Runner {
	t.Helper()
	runner, err := New(streams, Spec{
		Application:   "example-app",
		Pipeline:      "provider-ingestion",
		Group:         "gohorizon:example-app:production:jobs:provider-ingestion:workers",
		Consumer:      "worker-1",
		Handlers:      handlers,
		Concurrency:   2,
		Batch:         8,
		Block:         time.Millisecond,
		ClaimIdle:     time.Hour,
		ShutdownGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return runner
}

// start runs the runner and returns its stop function and a channel closed when Run returns.
func start(t *testing.T, runner *Runner) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runner.Run(ctx)
		close(done)
	}()
	return cancel, done
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func stop(t *testing.T, cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop")
	}
}

// TestRunnerAcknowledgesOnlyAfterTheHandlerReturns is the ordering the whole delivery model
// rests on: a delivery acknowledged before the write would lose the job on a crash at that
// instant (docs/adr/0015 item 2).
func TestRunnerAcknowledgesOnlyAfterTheHandlerReturns(t *testing.T) {
	streams := &fakeStream{}
	var mu sync.Mutex
	ackedWhileRunning := -1
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		mu.Lock()
		ackedWhileRunning = len(streams.acked())
		mu.Unlock()
		return nil
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, validEnvelope())}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Handled == 1 }, "the handler to run")
	stop(t, cancel, done)

	mu.Lock()
	observed := ackedWhileRunning
	mu.Unlock()
	if observed != 0 {
		t.Errorf("the delivery was acknowledged while the handler still ran (%d acks)", observed)
	}
	if got := streams.acked(); len(got) != 1 || got[0] != validEnvelope().JobID {
		t.Errorf("acks = %v, want the one entry after the handler returned", got)
	}
}

// TestRunnerWritesAResultForEachCompletion pins the result wiring: each completed entry asks the
// store to append one result, with the envelope's job and idempotency key when it decoded. A
// malformed entry has empty identifiers and carries the reason.
func TestRunnerWritesAResultForEachCompletion(t *testing.T) {
	streams := &fakeStream{}
	ok := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil })
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": ok})

	handled := validEnvelope()
	runner.handle(message(t, handled))
	unknown := validEnvelope()
	unknown.JobID = "01J0000000000000000000002"
	unknown.Handler = "no.such-handler"
	runner.handle(message(t, unknown))
	runner.handle(redis.StreamMessage{ID: "01J0000000000000000000bad", Fields: map[string]string{}})

	got := streams.results()
	if len(got) != 3 {
		t.Fatalf("result calls = %+v, want handled and two discards", got)
	}
	if got[0] != (resultCall{entryID: handled.JobID, jobID: handled.JobID, idempotencyKey: handled.IdempotencyKey, outcome: redis.ResultHandled}) {
		t.Errorf("handled result = %+v, want the envelope's identifiers", got[0])
	}
	if got[1].outcome != redis.ResultDiscarded || got[1].jobID != unknown.JobID || got[1].idempotencyKey != unknown.IdempotencyKey {
		t.Errorf("discarded result = %+v, want the decoded envelope's identifiers", got[1])
	}
	if got[2].outcome != redis.ResultDiscarded || got[2].jobID != "" || got[2].idempotencyKey != "" || got[2].reason == "" {
		t.Errorf("malformed result = %+v, want empty identifiers and the reason", got[2])
	}

	failStreams := &fakeStream{exhausted: true}
	failing := runnerFor(t, failStreams, map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return errors.New("destination refused") }),
	})
	exhausted := envelopeWithAttempts(1)
	exhausted.JobID = "01J0000000000000000000003"
	failing.handle(message(t, exhausted))
	got = failStreams.results()
	if len(got) != 1 || got[0].outcome != redis.ResultDeadLettered || got[0].jobID != exhausted.JobID || got[0].idempotencyKey != exhausted.IdempotencyKey || !strings.Contains(got[0].reason, "destination refused") {
		t.Errorf("dead-lettered result = %+v, want the envelope's identifiers and the failure", got)
	}
}

// TestTheRetriedDeliveryIsHandledOnce is the count's retry: an ack that fails leaves the
// entry pending and the handler runs again, so the handled job is the one whose ack succeeded.
func TestTheRetriedDeliveryIsHandledOnce(t *testing.T) {
	streams := &fakeStream{ackErr: errors.New("redis is not answering")}
	var runs atomic.Int32
	runner := runnerFor(t, streams, map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
			runs.Add(1)
			return nil
		}),
	})
	delivery := message(t, validEnvelope())

	runner.handle(delivery)
	if got := runner.Stats().Handled; got != 0 {
		t.Errorf("handled = %d after a failed ack, want 0", got)
	}
	if got := streams.acked(); len(got) != 0 {
		t.Errorf("acks = %v after a failed ack, want the delivery still pending", got)
	}

	// The retried delivery, now that the acknowledgement succeeds.
	streams.mu.Lock()
	streams.ackErr = nil
	streams.mu.Unlock()
	runner.handle(delivery)
	if got := runner.Stats().Handled; got != 1 {
		t.Errorf("handled = %d after the retried ack, want 1", got)
	}
	if got := streams.acked(); len(got) != 1 || got[0] != delivery.ID {
		t.Errorf("acks = %v after the retried ack, want the delivery acknowledged once", got)
	}
	if got := runs.Load(); got != 2 {
		t.Errorf("the handler ran %d times, want the retry to run it again", got)
	}
}

// TestRunnerLeavesAFailedDeliveryPending pins the retry: the entry is not acknowledged, so a
// claim delivers it again and the handler's unique key absorbs the duplicate.
func TestRunnerLeavesAFailedDeliveryPending(t *testing.T) {
	streams := &fakeStream{}
	var mu sync.Mutex
	calls := 0
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		mu.Lock()
		calls++
		mu.Unlock()
		return errors.New("the destination refused the batch")
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, validEnvelope())}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Failed == 1 }, "the handler to fail")
	stop(t, cancel, done)

	mu.Lock()
	grants := calls
	mu.Unlock()
	if grants != 1 {
		t.Fatalf("handler ran %d times, want once", grants)
	}
	if got := streams.acked(); len(got) != 0 {
		t.Errorf("acks = %v, want none: a failed delivery must stay pending", got)
	}
}

// TestRunnerDeliversADuplicateTwice pins decision 2: the runner does not deduplicate, because
// only the application's transaction can make the effect and its key atomic.
func TestRunnerDeliversADuplicateTwice(t *testing.T) {
	streams := &fakeStream{}
	var mu sync.Mutex
	seen := 0
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		mu.Lock()
		seen++
		mu.Unlock()
		return nil
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, validEnvelope()), message(t, validEnvelope())}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Handled == 2 }, "both deliveries")
	stop(t, cancel, done)

	mu.Lock()
	delivered := seen
	mu.Unlock()
	if delivered != 2 {
		t.Errorf("handler saw %d deliveries, want both: a duplicate is the handler's to absorb", delivered)
	}
	if got := streams.acked(); len(got) != 2 {
		t.Errorf("acks = %v, want both entries", got)
	}
}

// TestTheHandledCountSurvivesARestart is why the handled count is written to Redis too: a
// handled job followed by a restart before the next scrape would otherwise be lost, and the
// first runner's record is what the second starts from.
func TestTheHandledCountSurvivesARestart(t *testing.T) {
	handlers := map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil }),
	}
	streams := &fakeStream{batches: [][]redis.StreamMessage{{message(t, validEnvelope())}}}

	first := runnerFor(t, streams, handlers)
	stop, done := start(t, first)
	waitFor(t, time.Second, func() bool { return first.Stats().Handled == 1 }, "the first handled job")
	stop()
	<-done

	// The restart: a new runner reads the count the first one wrote before it serves anything.
	second := runnerFor(t, streams, handlers)
	stop, done = start(t, second)
	waitFor(t, 2*time.Second, func() bool { return second.Stats().Handled == 1 }, "the count the first runner wrote")
	stop()
	<-done
}

// TestTheDiscardedCountSurvivesARestart is why the count is written to Redis: a restart
// resets every in-memory sample, so a discard followed by one before the next scrape would
// otherwise never be the increase the alert reads.
func TestTheDiscardedCountSurvivesARestart(t *testing.T) {
	handlers := map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil }),
	}
	streams := &fakeStream{batches: [][]redis.StreamMessage{{
		// No payload: a redelivery cannot fix it, so it is discarded.
		{ID: "01J0000000000000000000a1", Fields: map[string]string{}},
	}}}

	first := runnerFor(t, streams, handlers)
	stop, done := start(t, first)
	waitFor(t, time.Second, func() bool { return first.Stats().Discarded == 1 }, "the first discard")
	stop()
	<-done

	// The restart: a new runner reads the count the first one wrote before it serves anything.
	second := runnerFor(t, streams, handlers)
	stop, done = start(t, second)
	waitFor(t, 2*time.Second, func() bool { return second.Stats().Discarded == 1 }, "the count the first runner wrote")

	streams.mu.Lock()
	streams.batches = [][]redis.StreamMessage{{
		{ID: "01J0000000000000000000a2", Fields: map[string]string{}},
	}}
	streams.mu.Unlock()
	waitFor(t, 2*time.Second, func() bool { return second.Stats().Discarded == 2 }, "the second discard, counted on top of the first")
	stop()
	<-done
}

// TestTheRetriedDiscardIsCountedOnce is the retry the count must not double: an ack that
// fails leaves the entry pending, and its redelivery is one discard, not two.
func TestTheRetriedDiscardIsCountedOnce(t *testing.T) {
	streams := &fakeStream{discardErr: errors.New("redis is not answering")}
	runner := runnerFor(t, streams, map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil }),
	})

	runner.discard("01J0000000000000000000f1", jobs.Envelope{}, "entry has no payload field")
	if got := runner.Stats().Discarded; got != 0 {
		t.Errorf("discarded = %d after the step failed, want 0", got)
	}
	if got := streams.acked(); len(got) != 0 {
		t.Errorf("acks = %v after the step failed, want the entry still pending", got)
	}

	// The retried delivery, now that the one step can write both.
	streams.mu.Lock()
	streams.discardErr = nil
	streams.mu.Unlock()
	runner.discard("01J0000000000000000000f1", jobs.Envelope{}, "entry has no payload field")
	if got := runner.Stats().Discarded; got != 1 {
		t.Errorf("discarded = %d after the retried step, want 1", got)
	}
	if got := streams.discarded; got != 1 {
		t.Errorf("the record = %d after the retried step, want 1", got)
	}
	if got := streams.acked(); len(got) != 1 {
		t.Errorf("acks = %v after the retried step, want it acknowledged once", got)
	}
}

// TestRunnerDiscardsWhatARedeliveryCannotFix covers the entries a retry would deliver forever:
// a malformed payload, an envelope for another pipeline, and a handler nobody registered.
func TestRunnerDiscardsWhatARedeliveryCannotFix(t *testing.T) {
	streams := &fakeStream{}
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		return nil
	})})

	foreign := validEnvelope()
	foreign.Pipeline = "another-pipeline"
	unknown := validEnvelope()
	unknown.JobID = "01J0000000000000000000001"
	unknown.Handler = "no.such-handler"
	broken := redis.StreamMessage{ID: "01J0000000000000000000002", Fields: map[string]string{"payload": "{not json"}}

	streams.batches = [][]redis.StreamMessage{{broken, message(t, foreign), message(t, unknown)}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Discarded == 3 }, "the three discards")
	stop(t, cancel, done)

	if got := streams.acked(); len(got) != 3 {
		t.Errorf("acks = %v, want every discarded entry acknowledged", got)
	}
}

// refusingHandler refuses every payload before it runs, and counts the executions it is given.
type refusingHandler struct {
	executed atomic.Int32
}

func (h *refusingHandler) Handle(context.Context, jobs.Envelope) error {
	h.executed.Add(1)
	return nil
}

func (h *refusingHandler) ValidatePayload(json.RawMessage) error {
	return errors.New("record_id is missing")
}

// TestRunnerDiscardsAPayloadItsHandlerRefuses: a refused payload is a permanent rejection. It is
// acknowledged and counted as discarded, never executed, and not counted as a handler failure, which
// would otherwise retry it.
func TestRunnerDiscardsAPayloadItsHandlerRefuses(t *testing.T) {
	streams := &fakeStream{}
	handler := &refusingHandler{}
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, validEnvelope())}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Discarded == 1 }, "the refused payload's discard")
	stop(t, cancel, done)

	if got := handler.executed.Load(); got != 0 {
		t.Errorf("the handler ran %d times for a payload it refused, want none", got)
	}
	if got := streams.acked(); len(got) != 1 {
		t.Errorf("acks = %v, want the refused entry acknowledged", got)
	}
	if got := runner.Stats().Failed; got != 0 {
		t.Errorf("Failed = %d, want no handler failure for a refused payload", got)
	}
}

// TestRunnerBoundsConcurrency proves the pool is the spec's, not one goroutine per entry.
func TestRunnerBoundsConcurrency(t *testing.T) {
	streams := &fakeStream{}
	var mu sync.Mutex
	inFlight, peak := 0, 0
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		mu.Lock()
		inFlight++
		if inFlight > peak {
			peak = inFlight
		}
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return nil
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	batch := make([]redis.StreamMessage, 6)
	for i := range batch {
		envelope := validEnvelope()
		envelope.JobID = "01J000000000000000000000" + string(rune('a'+i))
		batch[i] = message(t, envelope)
	}
	streams.batches = [][]redis.StreamMessage{batch}

	cancel, done := start(t, runner)
	waitFor(t, 10*time.Second, func() bool { return runner.Stats().Handled == 6 }, "all six deliveries")
	stop(t, cancel, done)

	mu.Lock()
	defer mu.Unlock()
	if peak > 2 {
		t.Errorf("peak concurrency = %d, want at most the spec's 2", peak)
	}
	if peak < 2 {
		t.Errorf("peak concurrency = %d, want the pool to be used", peak)
	}
}

// TestRunnerFinishesInFlightWorkOnStop pins the graceful half: a stop stops reading, and a
// handler that has begun its write finishes and is acknowledged.
func TestRunnerFinishesInFlightWorkOnStop(t *testing.T) {
	streams := &fakeStream{}
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		started <- struct{}{}
		<-release
		return nil
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, validEnvelope())}}

	cancel, done := start(t, runner)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("the handler never started")
	}
	cancel()

	select {
	case <-done:
		t.Fatal("Run returned while a handler was still writing")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop after the handler finished")
	}

	if got := streams.acked(); len(got) != 1 {
		t.Errorf("acks = %v, want the finished delivery acknowledged despite the stop", got)
	}
}

// TestRunnerRunsClaimedWorkThroughThePool is the difference the pool makes to a recovered
// delivery: two claimed entries must be able to run at the same time. Handled inline they would
// run one after the other, so the barrier in the handler would never be satisfied and the
// pipeline would sit behind a single attempt for as long as that attempt is allowed to take.
func TestRunnerRunsClaimedWorkThroughThePool(t *testing.T) {
	streams := &fakeStream{}

	var barrier sync.WaitGroup
	barrier.Add(2)
	joined := make(chan struct{}, 2)
	handler := jobs.HandlerFunc(func(ctx context.Context, _ jobs.Envelope) error {
		barrier.Done()
		barrier.Wait() // both claimed deliveries have to be in flight at once
		joined <- struct{}{}
		return nil
	})

	first := validEnvelope()
	first.JobID = "01J000000000000000000000a"
	second := validEnvelope()
	second.JobID = "01J000000000000000000000b"
	streams.claimed = []redis.StreamMessage{message(t, first), message(t, second)}

	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	cancel, done := start(t, runner)

	for i := 0; i < 2; i++ {
		select {
		case <-joined:
		case <-time.After(2 * time.Second):
			t.Fatal("a claimed delivery never ran: claims are not going through the pool")
		}
	}
	stop(t, cancel, done)

	if got := streams.acked(); len(got) != 2 {
		t.Errorf("acks = %v, want both claimed deliveries acknowledged", got)
	}
}

// validEnvelope is the envelope every runner test delivers. The contract's own fixture is
// unexported in pkg/jobs, so the runner keeps this copy of it.
func validEnvelope() jobs.Envelope {
	return jobs.Envelope{
		ProtocolVersion: jobs.Version,
		JobID:           "01J0000000000000000000000",
		Application:     "example-app",
		Pipeline:        "provider-ingestion",
		Handler:         "provider.fetch-and-store",
		IdempotencyKey:  "provider-a:record:12345",
		Payload:         json.RawMessage(`{"record_id":"12345"}`),
		Limits:          jobs.Limits{TimeoutSeconds: 120, MaxAttempts: 5},
	}
}

// failingRun delivers one envelope to a handler that always fails, and returns once that failure
// has been handled. It is the shape every dead-letter test shares.
func failingRun(t *testing.T, streams *fakeStream, envelope jobs.Envelope) *Runner {
	t.Helper()
	handler := jobs.HandlerFunc(func(context.Context, jobs.Envelope) error {
		return errors.New("the destination refused the batch")
	})
	runner := runnerFor(t, streams, map[string]jobs.Handler{"provider.fetch-and-store": handler})
	streams.batches = [][]redis.StreamMessage{{message(t, envelope)}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Failed == 1 }, "the handler to fail")
	stop(t, cancel, done)
	return runner
}

func envelopeWithAttempts(maxAttempts int) jobs.Envelope {
	envelope := validEnvelope()
	envelope.Limits.MaxAttempts = maxAttempts
	return envelope
}

// TestRunnerDeadLettersAnEntryThatUsedItsAttempts is the limit enforced: when the store reports the
// attempts are used up, the runner hands the store the limit, the reason and the payload, and counts
// the move. The acknowledgement is the store's part of the same step, so the runner does not ack.
func TestRunnerDeadLettersAnEntryThatUsedItsAttempts(t *testing.T) {
	streams := &fakeStream{exhausted: true}
	envelope := envelopeWithAttempts(2)
	runner := failingRun(t, streams, envelope)

	calls := streams.deadLettered()
	if len(calls) != 1 {
		t.Fatalf("dead-letter calls = %d, want 1", len(calls))
	}
	if calls[0].maxAttempts != 2 || calls[0].id != envelope.JobID {
		t.Errorf("dead-lettered %+v, want job %s with max_attempts 2", calls[0], envelope.JobID)
	}
	if !strings.Contains(calls[0].reason, "refused the batch") {
		t.Errorf("reason = %q, want the handler's error", calls[0].reason)
	}
	if calls[0].payload != message(t, envelope).Fields["payload"] {
		t.Errorf("payload handed to the store is not the delivered payload")
	}
	if got := runner.Stats().DeadLettered; got != 1 {
		t.Errorf("DeadLettered = %d, want 1", got)
	}
	if got := runner.Stats().Discarded; got != 0 {
		t.Errorf("Discarded = %d, want 0: a dead-lettered entry is not a discard", got)
	}
}

// TestRunnerLeavesAnEntryThatHasAttemptsLeft is the limit not yet reached: the store is asked, says
// no, and the failed delivery stays pending for the next claim, as it did before the limit existed.
func TestRunnerLeavesAnEntryThatHasAttemptsLeft(t *testing.T) {
	streams := &fakeStream{exhausted: false}
	runner := failingRun(t, streams, envelopeWithAttempts(5))

	if got := len(streams.deadLettered()); got != 1 {
		t.Fatalf("dead-letter calls = %d, want the check made once", got)
	}
	if got := runner.Stats().DeadLettered; got != 0 {
		t.Errorf("DeadLettered = %d, want 0", got)
	}
}

// TestRunnerKeepsRedeliveringWithoutAnAttemptLimit pins the compatibility rule: an envelope that
// asks for no limit (max_attempts 0) is never checked against one, so nothing it carried before this
// change is dead-lettered by it.
func TestRunnerKeepsRedeliveringWithoutAnAttemptLimit(t *testing.T) {
	streams := &fakeStream{exhausted: true}
	runner := failingRun(t, streams, envelopeWithAttempts(0))

	if got := len(streams.deadLettered()); got != 0 {
		t.Errorf("dead-letter calls = %d, want none without a limit", got)
	}
	if got := runner.Stats().DeadLettered; got != 0 {
		t.Errorf("DeadLettered = %d, want 0", got)
	}
}

// TestRunnerStaysPendingWhenTheDeadLetterStepFails is the failure mode: the store cannot run the
// step, so nothing is acknowledged and nothing is counted. The entry stays pending and the next
// claim tries again.
func TestRunnerStaysPendingWhenTheDeadLetterStepFails(t *testing.T) {
	streams := &fakeStream{exhausted: true, deadLetterErr: errors.New("redis is down")}
	runner := failingRun(t, streams, envelopeWithAttempts(1))

	if got := runner.Stats().DeadLettered; got != 0 {
		t.Errorf("DeadLettered = %d, want 0 when the step failed", got)
	}
	if got := streams.acked(); len(got) != 0 {
		t.Errorf("acks = %v, want none: a failed dead-letter must leave the entry pending", got)
	}
}

// TestTheDeadLetterCountSurvivesARestart is the count's lifetime: a runner that starts on a stream
// already holding three dead-lettered entries reports three, and a move from this run adds to that,
// so the figure does not restart at zero with the process.
func TestTheDeadLetterCountSurvivesARestart(t *testing.T) {
	streams := &fakeStream{exhausted: true, lettered: 3}
	runner := failingRun(t, streams, envelopeWithAttempts(1))

	if got := runner.Stats().DeadLettered; got != 4 {
		t.Errorf("DeadLettered = %d, want 4: three from before the restart and this one", got)
	}
}

// TestRunnerStartsWithoutADeadLetterCountWhenTheStoreCannotRead is the failure mode of the same
// load: a store that cannot read the count leaves it at zero, with a warning, and the runner still
// runs its jobs.
func TestRunnerStartsWithoutADeadLetterCountWhenTheStoreCannotRead(t *testing.T) {
	streams := &fakeStream{exhausted: false, letteredErr: errors.New("redis is down")}
	runner := failingRun(t, streams, envelopeWithAttempts(5))

	if got := runner.Stats().DeadLettered; got != 0 {
		t.Errorf("DeadLettered = %d, want 0 when the count could not be read", got)
	}
	if got := runner.Stats().Failed; got != 1 {
		t.Errorf("Failed = %d, want the handler still run once", got)
	}
}

type deadEntry struct{ payload, sourceID string }

// deadRunner is a runner whose dead-letter stream holds one stored entry, under the id 9-0, with a
// handler registered for the envelope it stores.
func deadRunner(t *testing.T, stored string) (*Runner, *fakeStream) {
	t.Helper()
	streams := &fakeStream{dead: map[string]deadEntry{"9-0": {payload: stored, sourceID: "4-0"}}}
	handlers := map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil }),
	}
	return runnerFor(t, streams, handlers), streams
}

func TestRequeueDeadJobMovesTheStoredEnvelopeBackAndReportsItsSource(t *testing.T) {
	stored, err := json.Marshal(validEnvelope())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	runner, streams := deadRunner(t, string(stored))

	requeued, source, err := runner.RequeueDeadJob(context.Background(), "9-0")
	if err != nil {
		t.Fatalf("RequeueDeadJob: %v", err)
	}
	if requeued != "requeued-9-0" || source != "4-0" {
		t.Errorf("RequeueDeadJob = %q, source %q; want the new entry and the source 4-0", requeued, source)
	}
	if len(streams.requeued) != 1 || len(streams.dead) != 0 {
		t.Errorf("requeued %v, left %v; want the one entry moved", streams.requeued, streams.dead)
	}
}

func TestRequeueDeadJobRefusesWhatTheRunnerWouldDiscard(t *testing.T) {
	foreign := validEnvelope()
	foreign.Application = "other-app"
	foreignJSON, err := json.Marshal(foreign)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	unregistered := validEnvelope()
	unregistered.Handler = "provider.unknown"
	unregisteredJSON, err := json.Marshal(unregistered)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	cases := map[string]string{
		"a payload that does not decode": "not an envelope",
		"another application's envelope": string(foreignJSON),
		"a handler this build lacks":     string(unregisteredJSON),
	}
	for name, stored := range cases {
		t.Run(name, func(t *testing.T) {
			runner, streams := deadRunner(t, stored)
			_, _, err := runner.RequeueDeadJob(context.Background(), "9-0")
			if !errors.Is(err, ErrDeadJobRefused) {
				t.Fatalf("RequeueDeadJob = %v; want ErrDeadJobRefused", err)
			}
			if len(streams.requeued) != 0 || len(streams.dead) != 1 {
				t.Errorf("requeued %v, left %v; a refused entry must stay where it is", streams.requeued, streams.dead)
			}
		})
	}
}

func TestRequeueDeadJobReportsAnEntryThatChangedAfterItWasRead(t *testing.T) {
	stored, err := json.Marshal(validEnvelope())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	runner, streams := deadRunner(t, string(stored))
	streams.changeOnRead = `{"protocol_version":1,"job_id":"replaced"}`

	_, _, err = runner.RequeueDeadJob(context.Background(), "9-0")
	if !errors.Is(err, ErrDeadJobChanged) {
		t.Fatalf("RequeueDeadJob = %v; want ErrDeadJobChanged", err)
	}
	if errors.Is(err, ErrDeadJobNotFound) {
		t.Errorf("RequeueDeadJob reported the entry as gone; it is still there")
	}
	if len(streams.requeued) != 0 {
		t.Errorf("requeued %v, want nothing moved", streams.requeued)
	}
}

func TestRequeueDeadJobReportsAnEntryThatIsGone(t *testing.T) {
	stored, err := json.Marshal(validEnvelope())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	runner, _ := deadRunner(t, string(stored))
	if _, _, err := runner.RequeueDeadJob(context.Background(), "missing"); !errors.Is(err, ErrDeadJobNotFound) {
		t.Errorf("RequeueDeadJob(missing) = %v; want ErrDeadJobNotFound", err)
	}
}

func TestPurgeDeadJobRemovesOnlyTheNamedEntry(t *testing.T) {
	stored, err := json.Marshal(validEnvelope())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	runner, streams := deadRunner(t, string(stored))
	if err := runner.PurgeDeadJob(context.Background(), "9-0"); err != nil {
		t.Fatalf("PurgeDeadJob: %v", err)
	}
	if len(streams.purged) != 1 || len(streams.dead) != 0 {
		t.Errorf("purged %v, left %v; want the one entry removed", streams.purged, streams.dead)
	}
	if err := runner.PurgeDeadJob(context.Background(), "9-0"); !errors.Is(err, ErrDeadJobNotFound) {
		t.Errorf("a second PurgeDeadJob = %v; want ErrDeadJobNotFound", err)
	}
}

// TestRecordHandledNeverMovesBack pins the ordering the concurrent workers can produce: a total
// that arrives after a larger one must not lower the handled count.
func TestRecordHandledNeverMovesBack(t *testing.T) {
	handlers := map[string]jobs.Handler{
		"provider.fetch-and-store": jobs.HandlerFunc(func(context.Context, jobs.Envelope) error { return nil }),
	}
	runner := runnerFor(t, &fakeStream{}, handlers)
	runner.recordHandled(6)
	runner.recordHandled(5)
	if got := runner.Stats().Handled; got != 6 {
		t.Fatalf("Handled = %d after a late total of 5, want 6", got)
	}
	runner.recordHandled(7)
	if got := runner.Stats().Handled; got != 7 {
		t.Errorf("Handled = %d after 7, want 7", got)
	}
}

// deadPage answers a DeadJobs read from entries held newest first, the way the stream orders them: the
// entries after before, up to count.
func deadPage(entries []redis.DeadEntry, before string, count int64) []redis.DeadEntry {
	start := 0
	if before != "" {
		start = len(entries)
		for i, entry := range entries {
			if entry.ID == before {
				start = i + 1
				break
			}
		}
	}
	end := start + int(count)
	if end > len(entries) {
		end = len(entries)
	}
	return entries[start:end]
}
