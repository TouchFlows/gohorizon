package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gohorizon/gohorizon/internal/redis"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// batchEntry is one admitted delivery waiting in a batch.
type batchEntry struct {
	id       string
	envelope jobs.Envelope
	payload  string
}

// runBatches is the loop of a batch pipeline. It reads this consumer's entries and holds them until the batch
// is full or its oldest entry has waited BatchWait, then hands the batch to the BatchHandler on this goroutine.
// A batch is one consumer's work, so the loop does not read the next one while the current one runs.
//
// A held entry stays pending. That is safe because BatchWait is shorter than ClaimIdle, so no claim reclaims it
// while it waits. An entry still held when the runner stops is left pending and is delivered again after
// ClaimIdle, the same answer a crash gets.
func (r *Runner) runBatches(ctx context.Context) {
	var held []batchEntry
	var oldest time.Time
	backoff := minBackoff
	// The zero time makes the first pass claim at once, so entries a crashed run left pending are
	// recovered at start, as the single-entry loop does.
	var lastClaim time.Time

	add := func(messages []redis.StreamMessage) {
		for _, message := range messages {
			envelope, payload, ok := r.admit(message)
			if !ok {
				continue
			}
			if len(held) == 0 {
				oldest = time.Now()
			}
			held = append(held, batchEntry{id: message.ID, envelope: envelope, payload: payload})
		}
	}
	flush := func() {
		take := min(len(held), r.spec.BatchSize)
		batch := held[:take]
		held = append([]batchEntry(nil), held[take:]...)
		if len(held) > 0 {
			oldest = time.Now()
		}
		r.handleBatch(batch)
	}

	for ctx.Err() == nil {
		if time.Since(lastClaim) >= r.spec.ClaimIdle {
			messages, err := r.streams.ClaimJobsGroup(ctx, r.spec.Pipeline, r.spec.Group, r.spec.Consumer, r.spec.ClaimIdle, int64(r.spec.BatchSize))
			if err != nil {
				if ctx.Err() == nil {
					r.warn("jobs runner could not claim pending entries", err)
				}
			} else {
				add(messages)
			}
			lastClaim = time.Now()
		}

		for len(held) >= r.spec.BatchSize {
			flush()
		}
		if len(held) > 0 && time.Since(oldest) >= r.spec.BatchWait {
			flush()
			continue
		}

		block := r.spec.Block
		if len(held) > 0 {
			if remaining := r.spec.BatchWait - time.Since(oldest); remaining < block {
				block = remaining
			}
		}
		if block < minBlock {
			block = minBlock
		}

		messages, err := r.streams.ReadJobsGroup(ctx, r.spec.Pipeline, r.spec.Group, r.spec.Consumer, ">", int64(r.spec.BatchSize-len(held)), block)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			r.warn("jobs runner could not read", err)
			if !wait(ctx, backoff) {
				break
			}
			backoff = grow(backoff)
			continue
		}
		backoff = minBackoff

		add(messages)
	}

	if len(held) > 0 {
		r.log.Warn("batch pipeline stopped with entries held; they stay pending until they are claimed", "entries", len(held))
	}
}

// handleBatch runs one batch as one attempt and applies each envelope's outcome. Each outcome is one step of the
// same kind the single-envelope path takes, so a crash between two of them leaves the rest pending and the
// redelivery handles them.
func (r *Runner) handleBatch(entries []batchEntry) {
	envelopes := make([]jobs.Envelope, len(entries))
	for i, entry := range entries {
		envelopes[i] = entry.envelope
	}

	attemptCtx, cancel := context.WithTimeout(context.Background(), time.Duration(r.spec.TimeoutSeconds)*time.Second)
	defer cancel()
	outcomes := r.spec.BatchHandler.HandleBatch(attemptCtx, envelopes)
	if len(outcomes) != len(entries) {
		mismatch := fmt.Errorf("batch handler returned %d outcomes for %d envelopes", len(outcomes), len(entries))
		outcomes = make([]jobs.Outcome, len(entries))
		for i := range outcomes {
			outcomes[i] = jobs.Outcome{Result: jobs.Retry, Err: mismatch}
		}
	}

	var acks []redis.JobResult
	for i, outcome := range outcomes {
		entry := entries[i]
		switch outcome.Result {
		case jobs.Ack:
			acks = append(acks, jobResultFor(entry.id, entry.envelope))
		case jobs.Discard:
			r.discard(entry.id, entry.envelope, discardReason(outcome.Err))
		default:
			// A retry, and any result the contract does not define, is a failure: it must not be
			// acknowledged as done.
			cause := outcome.Err
			if cause == nil {
				cause = errors.New("batch handler reported a retry without an error")
			}
			r.count(func(s *Stats) { s.Failed++ })
			r.warn("batch handler failed; the delivery stays pending", cause)
			r.deadLetterIfExhausted(entry.id, entry.envelope, entry.payload, cause)
		}
	}

	if len(acks) == 0 {
		return
	}
	handled, err := r.ack(acks...)
	if err != nil {
		return
	}
	r.recordHandled(handled)
}

func discardReason(err error) string {
	if err == nil {
		return "refused by the batch handler"
	}
	return "refused by the batch handler: " + err.Error()
}
