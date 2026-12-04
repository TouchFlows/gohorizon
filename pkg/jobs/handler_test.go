package jobs

import (
	"context"
	"errors"
	"testing"
)

// TestHandlerFuncRunsTheFunctionWithTheEnvelope pins the adapter: a function becomes a Handler that
// receives the envelope it was given and returns the function's answer, error included, because the
// runner acknowledges only on nil.
func TestHandlerFuncRunsTheFunctionWithTheEnvelope(t *testing.T) {
	want := errors.New("the destination refused the batch")
	var got Envelope
	var handler Handler = HandlerFunc(func(_ context.Context, envelope Envelope) error {
		got = envelope
		return want
	})

	err := handler.Handle(context.Background(), validEnvelope())
	if !errors.Is(err, want) {
		t.Fatalf("Handle returned %v, want the function's error", err)
	}
	if got.JobID != validEnvelope().JobID {
		t.Errorf("handler received job %q, want %q", got.JobID, validEnvelope().JobID)
	}
}
