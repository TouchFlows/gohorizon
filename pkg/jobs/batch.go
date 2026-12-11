package jobs

import "context"

// Result is what a batch handler decides for one envelope in its batch.
type Result int

const (
	// Ack means the envelope is done: it is acknowledged and counted as handled.
	Ack Result = iota
	// Retry means the envelope failed and stays pending. It is redelivered until it succeeds or
	// reaches its max_attempts, and then it is dead-lettered (docs/adr/0016).
	Retry
	// Discard means no redelivery can fix the envelope: it is acknowledged and counted as discarded.
	Discard
)

// Outcome is one envelope's verdict. Err is the failure a Retry reports, and the reason a Discard
// records; it may be nil.
type Outcome struct {
	Result Result
	Err    error
}

// BatchHandler executes several envelopes of one pipeline in a single call, so one upstream request
// can carry them together. It returns exactly one Outcome per envelope, in the same order. The
// runner acknowledges, retries or discards each envelope by its outcome; a batch whose outcomes do
// not match its envelopes is retried as a whole.
//
// The batch is one attempt. Its ctx is bounded by the pipeline's attempt timeout, which must be
// shorter than the runner's claim-idle window, so an attempt cannot still be running when its
// entries are reclaimed.
type BatchHandler interface {
	HandleBatch(ctx context.Context, batch []Envelope) []Outcome
}
