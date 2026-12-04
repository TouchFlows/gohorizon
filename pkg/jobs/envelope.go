// Package jobs is the public job contract of the execution plane: the envelope a producer in any
// language publishes, and the Handler interface an application or a licensed module implements to
// run one. The runner that consumes it is internal (internal/jobs; docs/adr/0015).
//
// The contract is deliberately not Laravel's: a Go consumer never deserializes the
// application's serialized job, and a producer in any language can publish the same envelope
// (handoff §4). Execution metadata and the business payload travel separately, so a handler
// receives one and the runner owns the other.
package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// Version is the only protocol version this service reads. A payload that names another
// version is refused rather than guessed at: the fields of a later version are not this
// service's to interpret.
const Version = 1

// MaxPayloadBytes bounds one envelope's payload. A producer that needs more has a pipeline,
// not a bigger message: an entry at this size stays inside the stream's memory and a
// redelivery cannot double it.
const MaxPayloadBytes = 1 << 20

// MaxIdempotencyKeyLength bounds the key the application's own ledger is built from. It is
// long enough for a composite source identifier and short enough that a key cannot become a
// payload of its own.
const MaxIdempotencyKeyLength = 200

// Limits are the execution bounds the producer asks for. They are metadata rather than
// payload: policy belongs to the envelope, business data belongs to the handler.
type Limits struct {
	// TimeoutSeconds bounds one attempt. Zero takes DefaultTimeoutSeconds.
	TimeoutSeconds int `json:"timeout_seconds"`
	// MaxAttempts is how many deliveries the producer considers useful. Once a delivery has
	// failed that many times, the runner moves the entry to the dead-letter stream instead of
	// redelivering it (docs/adr/0016). Zero is no limit: the entry is redelivered until it
	// succeeds, which is what an envelope that asks for nothing has always meant.
	MaxAttempts int `json:"max_attempts"`
}

// Envelope is one job as a producer publishes it and this service executes it.
type Envelope struct {
	ProtocolVersion int             `json:"protocol_version"`
	JobID           string          `json:"job_id"`
	Application     string          `json:"application"`
	Pipeline        string          `json:"pipeline"`
	Handler         string          `json:"handler"`
	IdempotencyKey  string          `json:"idempotency_key"`
	Payload         json.RawMessage `json:"payload"`
	Limits          Limits          `json:"limits"`
	TraceID         string          `json:"trace_id,omitempty"`
}

// segmentRE matches the names that become a Redis key segment, so a pipeline cannot escape
// its namespace (internal/redis/keys.go validates the same shape).
var segmentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Decode parses and validates one envelope. Unknown fields are tolerated: an additive field
// in the same protocol version must not break a reader, which is why the version is a number
// rather than the shape of the document.
func Decode(data []byte) (Envelope, error) {
	var envelope Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return Envelope{}, fmt.Errorf("decode job envelope: %w", err)
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// Validate refuses an envelope this service cannot execute or route. Every refusal names the
// field, because the producer's only sight of it is the acknowledgement it never receives.
func (e Envelope) Validate() error {
	if e.ProtocolVersion != Version {
		return fmt.Errorf("protocol_version %d is not the version this service reads (%d)", e.ProtocolVersion, Version)
	}
	if e.JobID == "" {
		return errors.New("job_id is required")
	}
	if len(e.JobID) > 128 {
		return fmt.Errorf("job_id is %d bytes, longer than the 128 this service keeps", len(e.JobID))
	}
	if !segmentRE.MatchString(e.Application) {
		return fmt.Errorf("application %q must match %s", e.Application, segmentRE)
	}
	if !segmentRE.MatchString(e.Pipeline) {
		return fmt.Errorf("pipeline %q must match %s", e.Pipeline, segmentRE)
	}
	if e.Handler == "" {
		return errors.New("handler is required")
	}
	if len(e.Handler) > 200 {
		return fmt.Errorf("handler is %d bytes, longer than the 200 this service routes on", len(e.Handler))
	}
	if e.IdempotencyKey == "" {
		return errors.New("idempotency_key is required: it is the key the application's own ledger uses")
	}
	if len(e.IdempotencyKey) > MaxIdempotencyKeyLength {
		return fmt.Errorf("idempotency_key is %d bytes, longer than the %d this service carries", len(e.IdempotencyKey), MaxIdempotencyKeyLength)
	}
	if len(e.Payload) == 0 {
		return errors.New("payload is required")
	}
	if len(e.Payload) > MaxPayloadBytes {
		return fmt.Errorf("payload is %d bytes, larger than the %d this service carries", len(e.Payload), MaxPayloadBytes)
	}
	if e.Limits.TimeoutSeconds < 0 {
		return fmt.Errorf("limits.timeout_seconds is %d, and a negative timeout is not a bound", e.Limits.TimeoutSeconds)
	}
	if e.Limits.MaxAttempts < 0 {
		return fmt.Errorf("limits.max_attempts is %d, and a negative attempt count is not a policy", e.Limits.MaxAttempts)
	}
	return nil
}

// Timeout is the bound for one attempt: the envelope's if it asked for one, the runner's
// default otherwise.
func (e Envelope) Timeout(fallback int) int {
	if e.Limits.TimeoutSeconds > 0 {
		return e.Limits.TimeoutSeconds
	}
	return fallback
}
