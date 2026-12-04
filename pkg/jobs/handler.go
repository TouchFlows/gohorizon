package jobs

import "context"

// Handler executes one envelope. Returning nil is the only thing that acknowledges a
// delivery; returning an error leaves the entry pending for a later claim, and the handler's
// own unique key is what makes the redelivery a no-op (docs/adr/0015 item 2).
type Handler interface {
	Handle(ctx context.Context, envelope Envelope) error
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(ctx context.Context, envelope Envelope) error

// Handle implements Handler.
func (f HandlerFunc) Handle(ctx context.Context, envelope Envelope) error { return f(ctx, envelope) }
