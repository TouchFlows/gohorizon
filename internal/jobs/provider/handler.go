// Package provider is the first native pipeline's handler: it takes a record the application
// already fetched, checks its shape, and writes it into the application's own table through a
// Sink (docs/adr/0015 item 1).
//
// It is deliberately small. The transformation belongs to the application; this handler's only
// promise is that a delivered record lands once, which it keeps by handing the envelope's
// idempotency key to a sink whose write is a no-op on that key (docs/adr/0015 item 2).
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// HandlerName is the name a pipeline configures to route here.
const HandlerName = "provider.fetch-and-store"

// maxFieldBytes bounds the two identifiers lifted out of the payload, so a record cannot turn
// its index columns into payloads of their own.
const maxFieldBytes = 200

// Payload is the documented business payload of this handler. It is the application's record,
// not a serialized Laravel job: a producer in any language can publish it (handoff §4).
type Payload struct {
	Source string `json:"source"`
	// RecordID identifies the record at the source. It is half of the application's unique key.
	RecordID string `json:"record_id"`
	// ObservedAt is when the source read the record, RFC 3339. Empty means now.
	ObservedAt string `json:"observed_at,omitempty"`
	// Data is the record as fetched, stored unchanged.
	Data json.RawMessage `json:"data"`
}

// Record is what the sink writes.
type Record struct {
	// IdempotencyKey is the envelope's, not the payload's: a producer cannot change it by
	// sending different data.
	IdempotencyKey string
	Source         string
	RecordID       string
	Data           json.RawMessage
	ObservedAt     time.Time
}

// Sink is the destination. MySQLSink writes to the application's database; a test supplies its
// own, which is why the handler's promise can be proved without a server.
type Sink interface {
	Store(ctx context.Context, record Record) error
}

// FetchAndStore is the handler itself: no state beyond the sink, so a pipeline's concurrency is
// the only limit on how many run at once.
type FetchAndStore struct {
	Sink Sink
}

// Handle validates the payload and hands it to the sink. Any error leaves the delivery
// unacknowledged, so it is retried and the sink's unique key makes the retry a no-op.
func (h FetchAndStore) Handle(ctx context.Context, envelope jobs.Envelope) error {
	if h.Sink == nil {
		return errors.New("the handler has no sink")
	}
	payload, observedAt, err := decodePayload(envelope.Payload)
	if err != nil {
		return err
	}
	return h.Sink.Store(ctx, Record{
		IdempotencyKey: envelope.IdempotencyKey,
		Source:         payload.Source,
		RecordID:       payload.RecordID,
		Data:           payload.Data,
		ObservedAt:     observedAt,
	})
}

// ValidatePayload refuses a payload before the runner calls Handle, so a payload that no delivery
// can store is discarded rather than retried (docs/architecture/open-core-design.md §10.10). It runs
// the published schema, then the handler's own checks: JSON Schema counts characters, so the byte
// bounds on the identifiers are enforced here as well.
func (h FetchAndStore) ValidatePayload(raw json.RawMessage) error {
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("decode payload: %w", err)
	}
	if err := providerPayloadSchema.Validate(instance); err != nil {
		return fmt.Errorf("payload does not match its schema: %w", err)
	}
	_, _, err = decodePayload(raw)
	return err
}

// decodePayload checks the handler's payload rules and reads the observation time, which defaults
// to now when the payload does not carry one.
func decodePayload(raw json.RawMessage) (Payload, time.Time, error) {
	var payload Payload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return Payload{}, time.Time{}, fmt.Errorf("decode payload: %w", err)
	}
	if payload.Source == "" {
		return Payload{}, time.Time{}, errors.New("payload requires source")
	}
	if len(payload.Source) > maxFieldBytes {
		return Payload{}, time.Time{}, fmt.Errorf("payload source is %d bytes, longer than the %d this handler indexes", len(payload.Source), maxFieldBytes)
	}
	if payload.RecordID == "" {
		return Payload{}, time.Time{}, errors.New("payload requires record_id")
	}
	if len(payload.RecordID) > maxFieldBytes {
		return Payload{}, time.Time{}, fmt.Errorf("payload record_id is %d bytes, longer than the %d this handler indexes", len(payload.RecordID), maxFieldBytes)
	}
	if len(payload.Data) == 0 {
		return Payload{}, time.Time{}, errors.New("payload requires data")
	}

	observedAt := time.Now().UTC()
	if payload.ObservedAt != "" {
		parsed, err := time.Parse(time.RFC3339, payload.ObservedAt)
		if err != nil {
			return Payload{}, time.Time{}, fmt.Errorf("payload observed_at is not RFC 3339: %w", err)
		}
		observedAt = parsed.UTC()
	}
	return payload, observedAt, nil
}

// NewHandlers opens one sink per configured table and returns the handlers this build
// implements, ready for supervisor.WithHandlers. A pipeline naming a handler this package does
// not implement is skipped here: the service refuses startup for it with the clearer message.
//
// Every failure here happens before the first job is read, and the returned close function
// releases whatever was opened.
func NewHandlers(ctx context.Context, app config.Application) (map[string]jobs.Handler, func() error, error) {
	handlers := make(map[string]jobs.Handler)
	if len(app.Pipelines) == 0 {
		return handlers, func() error { return nil }, nil
	}

	// The table a handler writes is chosen per pipeline, so two pipelines naming the same
	// handler would have two sinks for one name. Refusing is the only answer that does not
	// silently pick one.
	tableOf := make(map[string]string, len(app.Pipelines))
	sinks := make(map[string]*MySQLSink, len(app.Pipelines))
	var opened []*MySQLSink
	closeAll := func() error {
		var first error
		for _, sink := range opened {
			if err := sink.Close(); err != nil && first == nil {
				first = err
			}
		}
		return first
	}

	for _, pipeline := range app.Pipelines {
		for _, name := range pipeline.Handlers {
			if name != HandlerName {
				continue
			}
			if table, taken := tableOf[name]; taken && table != pipeline.Table {
				return nil, closeAll, fmt.Errorf("handler %q is configured by two pipelines writing different tables (%q and %q); give each pipeline its own handler", name, table, pipeline.Table)
			}
			tableOf[name] = pipeline.Table
		}
	}

	for name, table := range tableOf {
		sink, ok := sinks[table]
		if !ok {
			dsn, err := app.Database.DSN()
			if err != nil {
				return nil, closeAll, err
			}
			openedSink, err := OpenMySQL(ctx, dsn, table)
			if err != nil {
				return nil, closeAll, err
			}
			sink = openedSink
			sinks[table] = sink
			opened = append(opened, sink)
		}
		handlers[name] = FetchAndStore{Sink: sink}
	}

	return handlers, closeAll, nil
}
