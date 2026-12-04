package jobs

import (
	"encoding/json"
	"strings"
	"testing"
)

func validEnvelope() Envelope {
	return Envelope{
		ProtocolVersion: Version,
		JobID:           "01J0000000000000000000000",
		Application:     "example-app",
		Pipeline:        "provider-ingestion",
		Handler:         "provider.fetch-and-store",
		IdempotencyKey:  "provider-a:record:12345",
		Payload:         json.RawMessage(`{"record_id":"12345"}`),
		Limits:          Limits{TimeoutSeconds: 120, MaxAttempts: 5},
	}
}

func TestEnvelopeRoundTripsThroughTheWire(t *testing.T) {
	body, err := json.Marshal(validEnvelope())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	decoded, err := Decode(body)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if decoded.Handler != "provider.fetch-and-store" {
		t.Errorf("handler = %q, want the published one", decoded.Handler)
	}
	if string(decoded.Payload) != `{"record_id":"12345"}` {
		t.Errorf("payload = %s, want it unchanged", decoded.Payload)
	}
}

func TestEnvelopeRefusesWhatItCannotExecute(t *testing.T) {
	cases := map[string]func(*Envelope){
		"another protocol version":             func(e *Envelope) { e.ProtocolVersion = Version + 1 },
		"no job id":                            func(e *Envelope) { e.JobID = "" },
		"an application that is not a segment": func(e *Envelope) { e.Application = "Example-App" },
		"a pipeline that would escape its key": func(e *Envelope) { e.Pipeline = "prod:uction" },
		"no handler":                           func(e *Envelope) { e.Handler = "" },
		"no idempotency key":                   func(e *Envelope) { e.IdempotencyKey = "" },
		"an idempotency key longer than the ledger carries": func(e *Envelope) {
			e.IdempotencyKey = strings.Repeat("k", MaxIdempotencyKeyLength+1)
		},
		"no payload":                           func(e *Envelope) { e.Payload = nil },
		"a payload past the size this carries": func(e *Envelope) { e.Payload = json.RawMessage(`"` + strings.Repeat("x", MaxPayloadBytes) + `"`) },
		"a negative timeout":                   func(e *Envelope) { e.Limits.TimeoutSeconds = -1 },
		"a negative attempt count":             func(e *Envelope) { e.Limits.MaxAttempts = -1 },
	}
	for name, change := range cases {
		envelope := validEnvelope()
		change(&envelope)
		if err := envelope.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestEnvelopeToleratesAnAdditiveField(t *testing.T) {
	body := []byte(`{
		"protocol_version": 1,
		"job_id": "01J0000000000000000000000",
		"application": "example-app",
		"pipeline": "provider-ingestion",
		"handler": "provider.fetch-and-store",
		"idempotency_key": "provider-a:record:12345",
		"payload": {"record_id": "12345"},
		"limits": {"timeout_seconds": 120, "max_attempts": 5},
		"added_in_the_same_version": true
	}`)
	if _, err := Decode(body); err != nil {
		t.Fatalf("a field this service does not know broke the decode: %v", err)
	}
}

func TestEnvelopeTimeoutFallsBackToTheRunnersDefault(t *testing.T) {
	envelope := validEnvelope()
	envelope.Limits.TimeoutSeconds = 0
	if got := envelope.Timeout(300); got != 300 {
		t.Errorf("Timeout = %d, want the runner's 300", got)
	}
	envelope.Limits.TimeoutSeconds = 45
	if got := envelope.Timeout(300); got != 45 {
		t.Errorf("Timeout = %d, want the envelope's 45", got)
	}
}
