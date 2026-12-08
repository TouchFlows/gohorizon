// Package harness publishes the envelopes a producer sends into a native pipeline, one builder per
// case of the conformance list in docs/architecture/job-wire-contract.md §10. It is support code
// for the local harness; the service does not import it.
package harness

import (
	"context"
	"encoding/json"
	"fmt"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gohorizon/gohorizon/internal/redis"
)

const (
	Application = "gohorizon-harness"
	Environment = "harness"
	Pipeline    = "harness-provider"
	Handler     = "provider.fetch-and-store"
)

// Envelope is a protocol v1 envelope for the harness pipeline, carrying the given payload.
// Callers vary one field at a time to make the cases of §10.
func Envelope(jobID, idempotencyKey string, payload any) map[string]any {
	return map[string]any{
		"protocol_version": 1,
		"job_id":           jobID,
		"application":      Application,
		"pipeline":         Pipeline,
		"handler":          Handler,
		"idempotency_key":  idempotencyKey,
		"payload":          payload,
		"limits":           map[string]any{"timeout_seconds": 0, "max_attempts": 2},
	}
}

// Record is a payload the provider.fetch-and-store schema accepts: source and record_id are
// required, and data is stored unchanged.
func Record(source, recordID string, data map[string]any) map[string]any {
	return map[string]any{"source": source, "record_id": recordID, "data": data}
}

// With returns a copy of the envelope with the given fields replaced, so a case changes only what
// it tests.
func With(envelope map[string]any, changes map[string]any) map[string]any {
	out := make(map[string]any, len(envelope)+len(changes))
	for k, v := range envelope {
		out[k] = v
	}
	for k, v := range changes {
		out[k] = v
	}
	return out
}

// Marshal encodes an envelope as the document the payload field carries.
func Marshal(envelope map[string]any) ([]byte, error) {
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("encode envelope: %w", err)
	}
	return data, nil
}

// Publish appends one entry with a single payload field to the pipeline's job stream, as a producer
// does: one XADD, no MAXLEN, because a job that has not run must not be trimmed (§1).
func Publish(ctx context.Context, rdb *goredis.Client, keys redis.Keys, pipeline string, body []byte) (string, error) {
	stream, err := keys.Jobs(pipeline)
	if err != nil {
		return "", fmt.Errorf("job stream for %s: %w", pipeline, err)
	}
	id, err := rdb.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"payload": string(body)}}).Result()
	if err != nil {
		return "", fmt.Errorf("publish to %s: %w", stream, err)
	}
	return id, nil
}

// SinkRefused is a payload the schema and the handler both accept and the database refuses: the
// data holds a lone surrogate escape, which is valid JSON text, so it passes validation and stays
// raw, but the application's JSON column rejects it. The marker rides in the same data so a test
// can check that the listing never shows it.
func SinkRefused(source, recordID, marker string) map[string]any {
	quoted, _ := json.Marshal(marker)
	data := json.RawMessage(fmt.Sprintf(`{"a":"\ud800","marker":%s}`, quoted))
	return map[string]any{"source": source, "record_id": recordID, "data": data}
}
