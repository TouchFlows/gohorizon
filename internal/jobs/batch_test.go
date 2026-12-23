package jobs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// recordingBatch records the job ids of every batch it is given, and answers each envelope with decide.
type recordingBatch struct {
	mu     sync.Mutex
	calls  [][]string
	decide func(jobs.Envelope) jobs.Outcome
	// answer, when set, replaces the per-envelope answers with a fixed slice, for the mismatch test.
	answer []jobs.Outcome
}

func (b *recordingBatch) HandleBatch(_ context.Context, batch []jobs.Envelope) []jobs.Outcome {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := make([]string, len(batch))
	for i, envelope := range batch {
		ids[i] = envelope.JobID
	}
	b.calls = append(b.calls, ids)
	if b.answer != nil {
		return b.answer
	}
	outcomes := make([]jobs.Outcome, len(batch))
	for i, envelope := range batch {
		outcomes[i] = b.decide(envelope)
	}
	return outcomes
}

func (b *recordingBatch) batches() [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([][]string(nil), b.calls...)
}

// batchSpec returns a valid batch spec whose claim window is far away, so only the batch rules are exercised.
func batchSpec(handler jobs.BatchHandler, size int, wait time.Duration) Spec {
	return Spec{
		Application:    "example-app",
		Pipeline:       "provider-ingestion",
		Group:          "gohorizon:example-app:production:jobs:provider-ingestion:workers",
		Consumer:       "worker-1",
		BatchHandler:   handler,
		BatchSize:      size,
		BatchWait:      wait,
		Block:          time.Millisecond,
		ClaimIdle:      time.Hour,
		TimeoutSeconds: 60,
		ShutdownGrace:  2 * time.Second,
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func batchRunner(t *testing.T, streams Stream, handler jobs.BatchHandler, size int, wait time.Duration) *Runner {
	t.Helper()
	runner, err := New(streams, batchSpec(handler, size, wait))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return runner
}

// envelopeWithID is validEnvelope with its own job id, so a batch can hold several distinct deliveries.
func envelopeWithID(id string) jobs.Envelope {
	envelope := validEnvelope()
	envelope.JobID = id
	return envelope
}

func TestBatchFlushesWhenItIsFull(t *testing.T) {
	streams := &fakeStream{}
	handler := &recordingBatch{decide: func(jobs.Envelope) jobs.Outcome { return jobs.Outcome{Result: jobs.Ack} }}
	runner := batchRunner(t, streams, handler, 3, time.Minute)
	streams.batches = [][]redis.StreamMessage{{
		message(t, envelopeWithID("01J0000000000000000000001")),
		message(t, envelopeWithID("01J0000000000000000000002")),
		message(t, envelopeWithID("01J0000000000000000000003")),
	}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Handled == 3 }, "the full batch to be handled")
	stop(t, cancel, done)

	calls := handler.batches()
	if len(calls) != 1 || strings.Join(calls[0], ",") != "01J0000000000000000000001,01J0000000000000000000002,01J0000000000000000000003" {
		t.Errorf("batches = %v, want one batch of the three envelopes in delivery order", calls)
	}
	if got := streams.acked(); len(got) != 3 {
		t.Errorf("acks = %v, want all three acknowledged after the batch", got)
	}
}

func TestPartialBatchFlushesAfterItsWait(t *testing.T) {
	streams := &fakeStream{}
	handler := &recordingBatch{decide: func(jobs.Envelope) jobs.Outcome { return jobs.Outcome{Result: jobs.Ack} }}
	runner := batchRunner(t, streams, handler, 100, 50*time.Millisecond)
	streams.batches = [][]redis.StreamMessage{{
		message(t, envelopeWithID("01J0000000000000000000001")),
		message(t, envelopeWithID("01J0000000000000000000002")),
	}}

	started := time.Now()
	cancel, done := start(t, runner)
	waitFor(t, 2*time.Second, func() bool { return runner.Stats().Handled == 2 }, "the partial batch to be handled")
	stop(t, cancel, done)

	if calls := handler.batches(); len(calls) != 1 || len(calls[0]) != 2 {
		t.Errorf("batches = %v, want one partial batch of the two envelopes", calls)
	}
	if waited := time.Since(started); waited < 40*time.Millisecond {
		t.Errorf("the partial batch flushed after %s, before its wait", waited)
	}
}

func TestBatchOutcomesApplyPerEnvelope(t *testing.T) {
	streams := &fakeStream{exhausted: true}
	handler := &recordingBatch{decide: func(envelope jobs.Envelope) jobs.Outcome {
		switch envelope.JobID {
		case "01J0000000000000000000002":
			return jobs.Outcome{Result: jobs.Discard, Err: errors.New("the project refused the document")}
		case "01J0000000000000000000003":
			return jobs.Outcome{Result: jobs.Retry, Err: errors.New("the destination was busy")}
		default:
			return jobs.Outcome{Result: jobs.Ack}
		}
	}}
	runner := batchRunner(t, streams, handler, 3, time.Minute)
	last := envelopeWithID("01J0000000000000000000003")
	last.Limits.MaxAttempts = 1
	streams.batches = [][]redis.StreamMessage{{
		message(t, envelopeWithID("01J0000000000000000000001")),
		message(t, envelopeWithID("01J0000000000000000000002")),
		message(t, last),
	}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool {
		stats := runner.Stats()
		return stats.Handled == 1 && stats.Discarded == 1 && stats.DeadLettered == 1
	}, "one ack, one discard and one dead letter")
	stop(t, cancel, done)

	// The discard is one step inside the batch, and the batch's acknowledgements follow it, so the
	// discarded id comes first. Both must be acknowledged.
	got := streams.acked()
	if len(got) != 2 || !contains(got, "01J0000000000000000000001") || !contains(got, "01J0000000000000000000002") {
		t.Errorf("acks = %v, want the acknowledged and the discarded envelope", got)
	}
	dead := streams.deadLettered()
	if len(dead) != 1 || dead[0].id != "01J0000000000000000000003" || dead[0].maxAttempts != 1 {
		t.Errorf("dead letters = %+v, want the retried envelope at its attempt limit", dead)
	}
	if got := runner.Stats().Failed; got != 1 {
		t.Errorf("failed attempts = %d, want the one retry", got)
	}
	wantOutcomes := map[string]string{
		"01J0000000000000000000001": redis.ResultHandled,
		"01J0000000000000000000002": redis.ResultDiscarded,
		"01J0000000000000000000003": redis.ResultDeadLettered,
	}
	gotResults := streams.results()
	if len(gotResults) != len(wantOutcomes) {
		t.Fatalf("result calls = %+v, want one per completed envelope", gotResults)
	}
	for _, call := range gotResults {
		if wantOutcomes[call.jobID] != call.outcome {
			t.Errorf("result for %s = %+v, want outcome %s", call.jobID, call, wantOutcomes[call.jobID])
		}
		if call.idempotencyKey != validEnvelope().IdempotencyKey {
			t.Errorf("result for %s carries idempotency_key %q, want the envelope's key", call.jobID, call.idempotencyKey)
		}
	}
}

func TestBatchOutcomeMismatchRetriesTheWholeBatch(t *testing.T) {
	streams := &fakeStream{}
	handler := &recordingBatch{answer: []jobs.Outcome{{Result: jobs.Ack}}}
	runner := batchRunner(t, streams, handler, 2, time.Minute)
	streams.batches = [][]redis.StreamMessage{{
		message(t, envelopeWithID("01J0000000000000000000001")),
		message(t, envelopeWithID("01J0000000000000000000002")),
	}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Failed == 2 }, "both envelopes to fail as one batch")
	stop(t, cancel, done)

	if got := streams.acked(); len(got) != 0 {
		t.Errorf("acks = %v, want nothing acknowledged when the outcomes do not match the batch", got)
	}
	if moved := streams.lettered; moved != 0 {
		t.Errorf("dead-lettered %d entries, want none while their attempts are not used", moved)
	}
}

func TestBatchRecoversPendingEntriesAtStart(t *testing.T) {
	streams := &fakeStream{}
	handler := &recordingBatch{decide: func(jobs.Envelope) jobs.Outcome { return jobs.Outcome{Result: jobs.Ack} }}
	runner := batchRunner(t, streams, handler, 1, time.Minute)
	streams.claimed = []redis.StreamMessage{message(t, envelopeWithID("01J0000000000000000000009"))}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool { return runner.Stats().Handled == 1 }, "the claimed entry to be handled at start")
	stop(t, cancel, done)

	if calls := handler.batches(); len(calls) != 1 || calls[0][0] != "01J0000000000000000000009" {
		t.Errorf("batches = %v, want the claimed entry in a batch", calls)
	}
}

func TestBatchDiscardsWhatCannotRunBeforeTheHandler(t *testing.T) {
	streams := &fakeStream{}
	handler := &recordingBatch{decide: func(jobs.Envelope) jobs.Outcome { return jobs.Outcome{Result: jobs.Ack} }}
	runner := batchRunner(t, streams, handler, 2, 50*time.Millisecond)

	foreign := envelopeWithID("01J0000000000000000000002")
	foreign.Pipeline = "another-pipeline"
	streams.batches = [][]redis.StreamMessage{{
		message(t, envelopeWithID("01J0000000000000000000001")),
		message(t, foreign),
	}}

	cancel, done := start(t, runner)
	waitFor(t, time.Second, func() bool {
		stats := runner.Stats()
		return stats.Handled == 1 && stats.Discarded == 1
	}, "the valid envelope handled and the foreign one discarded")
	stop(t, cancel, done)

	calls := handler.batches()
	if len(calls) != 1 || len(calls[0]) != 1 || calls[0][0] != "01J0000000000000000000001" {
		t.Errorf("batches = %v, want only the runnable envelope in the batch", calls)
	}
}

func TestNewRefusesAnInvalidBatchSpec(t *testing.T) {
	handler := &recordingBatch{decide: func(jobs.Envelope) jobs.Outcome { return jobs.Outcome{Result: jobs.Ack} }}
	valid := func() Spec { return batchSpec(handler, 3, time.Second) }

	cases := map[string]struct {
		mutate func(*Spec)
		want   string
	}{
		"handlers alongside a batch handler": {
			func(s *Spec) { s.Handlers = map[string]jobs.Handler{"x": jobs.HandlerFunc(nil)} },
			"takes a BatchHandler, not Handlers",
		},
		"a batch size of zero":        {func(s *Spec) { s.BatchSize = 0 }, "batch size must be from 1 to 100"},
		"a batch size over the limit": {func(s *Spec) { s.BatchSize = MaxBatchSize + 1 }, "batch size must be from 1 to 100"},
		"a wait that is not positive": {func(s *Spec) { s.BatchWait = 0 }, "batch wait must be positive"},
		"a wait as long as the claim idle": {
			func(s *Spec) { s.BatchWait = time.Hour },
			"must be shorter than the claim idle",
		},
		"an attempt as long as the claim idle": {
			func(s *Spec) { s.TimeoutSeconds = 3600 },
			"attempt timeout",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := valid()
			tc.mutate(&spec)
			_, err := New(&fakeStream{}, spec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New error = %v, want one containing %q", err, tc.want)
			}
		})
	}

	if _, err := New(&fakeStream{}, valid()); err != nil {
		t.Errorf("a valid batch spec was refused: %v", err)
	}
}
