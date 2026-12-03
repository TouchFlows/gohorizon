package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/jobs"
)

// memorySink is the Sink the handler is proved against: no server, and it records exactly what
// it was given.
type memorySink struct {
	records []Record
	err     error
}

func (m *memorySink) Store(_ context.Context, record Record) error {
	if m.err != nil {
		return m.err
	}
	m.records = append(m.records, record)
	return nil
}

func envelope(t *testing.T, body string) jobs.Envelope {
	t.Helper()
	if !json.Valid([]byte(body)) {
		t.Fatalf("test payload is not JSON: %s", body)
	}
	return jobs.Envelope{
		ProtocolVersion: jobs.Version,
		JobID:           "01J0000000000000000000000",
		Application:     "example-app",
		Pipeline:        "provider-ingestion",
		Handler:         HandlerName,
		IdempotencyKey:  "provider-a:record:12345",
		Payload:         json.RawMessage(body),
	}
}

// TestFetchAndStoreWritesTheRecordItWasGiven is the handler's whole contract: identifiers from
// the payload, the idempotency key from the envelope, and the data untouched.
func TestFetchAndStoreWritesTheRecordItWasGiven(t *testing.T) {
	sink := &memorySink{}
	handler := FetchAndStore{Sink: sink}

	body := `{"source":"provider-a","record_id":"12345","observed_at":"2026-12-01T10:00:00Z","data":{"total":420}}`
	if err := handler.Handle(context.Background(), envelope(t, body)); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	if len(sink.records) != 1 {
		t.Fatalf("sink received %d records, want one", len(sink.records))
	}
	record := sink.records[0]
	if record.IdempotencyKey != "provider-a:record:12345" {
		t.Errorf("idempotency key = %q, want the envelope's", record.IdempotencyKey)
	}
	if record.Source != "provider-a" || record.RecordID != "12345" {
		t.Errorf("record = %+v, want the payload's identifiers", record)
	}
	if string(record.Data) != `{"total":420}` {
		t.Errorf("data = %s, want it unchanged", record.Data)
	}
	if want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC); !record.ObservedAt.Equal(want) {
		t.Errorf("observed at = %v, want %v", record.ObservedAt, want)
	}
}

func TestFetchAndStoreStampsAnAbsentObservedAt(t *testing.T) {
	sink := &memorySink{}
	before := time.Now().UTC().Add(-time.Second)

	if err := (FetchAndStore{Sink: sink}).Handle(context.Background(),
		envelope(t, `{"source":"provider-a","record_id":"1","data":{}}`)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := sink.records[0].ObservedAt; got.Before(before) || got.After(time.Now().UTC().Add(time.Second)) {
		t.Errorf("observed at = %v, want the time of the attempt", got)
	}
}

// TestFetchAndStoreRefusesAPayloadItCannotStore covers every refusal: each leaves the delivery
// unacknowledged, so it is retried rather than silently dropped.
func TestFetchAndStoreRefusesAPayloadItCannotStore(t *testing.T) {
	cases := map[string]string{
		"not an object":       `{"source":42}`,
		"no source":           `{"record_id":"1","data":{}}`,
		"no record id":        `{"source":"provider-a","data":{}}`,
		"no data":             `{"source":"provider-a","record_id":"1"}`,
		"observed_at not RFC": `{"source":"provider-a","record_id":"1","observed_at":"yesterday","data":{}}`,
		"source too long":     `{"source":"` + strings.Repeat("s", maxFieldBytes+1) + `","record_id":"1","data":{}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			sink := &memorySink{}
			if err := (FetchAndStore{Sink: sink}).Handle(context.Background(), envelope(t, body)); err == nil {
				t.Fatal("Handle accepted a payload it cannot store")
			}
			if len(sink.records) != 0 {
				t.Errorf("sink received %d records, want none", len(sink.records))
			}
		})
	}
}

func TestFetchAndStoreKeepsTheDeliveryPendingWhenTheSinkFails(t *testing.T) {
	sink := &memorySink{err: errors.New("the table is unreachable")}
	err := (FetchAndStore{Sink: sink}).Handle(context.Background(),
		envelope(t, `{"source":"provider-a","record_id":"1","data":{}}`))
	if err == nil || !strings.Contains(err.Error(), "reachable") {
		t.Fatalf("Handle = %v, want the sink's failure", err)
	}
}

func TestFetchAndStoreRefusesANilSink(t *testing.T) {
	if err := (FetchAndStore{}).Handle(context.Background(),
		envelope(t, `{"source":"provider-a","record_id":"1","data":{}}`)); err == nil {
		t.Fatal("Handle ran without a sink")
	}
}

// TestNewHandlersWithoutPipelinesOpensNothing pins the additive default: no pipeline means no
// database connection attempt at all.
func TestNewHandlersWithoutPipelinesOpensNothing(t *testing.T) {
	app := config.Application{ID: "example-app", Environment: "production"}
	handlers, closeSinks, err := NewHandlers(context.Background(), app)
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}
	if len(handlers) != 0 {
		t.Errorf("handlers = %v, want none", handlers)
	}
	if err := closeSinks(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestNewHandlersRefusesAnUnsetDSN(t *testing.T) {
	app := config.Application{
		ID:          "example-app",
		Environment: "production",
		Database:    config.Database{DSNEnv: "GOHORIZON_TEST_UNSET_DSN"},
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{HandlerName},
			Table:    "provider_records",
		}},
	}
	_, closeSinks, err := NewHandlers(context.Background(), app)
	if err == nil {
		_ = closeSinks()
		t.Fatal("NewHandlers accepted an unset DSN")
	}
	if !strings.Contains(err.Error(), "DSN") {
		t.Errorf("error %q does not name the DSN", err)
	}
}

func TestNewHandlersRefusesADSNThatIsNotMySQL(t *testing.T) {
	t.Setenv("GOHORIZON_TEST_BAD_DSN", "this is not a mysql dsn")
	app := config.Application{
		ID:          "example-app",
		Environment: "production",
		Database:    config.Database{DSNEnv: "GOHORIZON_TEST_BAD_DSN"},
		Pipelines: []config.Pipeline{{
			Name:     "provider-ingestion",
			Handlers: []string{HandlerName},
			Table:    "provider_records",
		}},
	}
	_, closeSinks, err := NewHandlers(context.Background(), app)
	if err == nil {
		_ = closeSinks()
		t.Fatal("NewHandlers accepted a DSN that is not MySQL")
	}
	if !strings.Contains(err.Error(), "MySQL DSN") {
		t.Errorf("error %q does not say what is wrong with the DSN", err)
	}
}

// TestNewHandlersRefusesOneHandlerWritingTwoTables is the ambiguity it must not resolve
// silently: two pipelines name the same handler, and each names its own table.
func TestNewHandlersRefusesOneHandlerWritingTwoTables(t *testing.T) {
	t.Setenv("GOHORIZON_TEST_UNUSED_DSN", "user:pass@tcp(127.0.0.1:1)/application")
	app := config.Application{
		ID:          "example-app",
		Environment: "production",
		Database:    config.Database{DSNEnv: "GOHORIZON_TEST_UNUSED_DSN"},
		Pipelines: []config.Pipeline{
			{Name: "first", Handlers: []string{HandlerName}, Table: "first_records"},
			{Name: "second", Handlers: []string{HandlerName}, Table: "second_records"},
		},
	}
	_, closeSinks, err := NewHandlers(context.Background(), app)
	if err == nil {
		_ = closeSinks()
		t.Fatal("NewHandlers accepted one handler writing two tables")
	}
	for _, want := range []string{"first_records", "second_records"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// TestNewHandlersLeavesUnimplementedHandlersToTheService: the service refuses startup for a name
// this build does not implement, and this factory does not try to open anything for it.
func TestNewHandlersLeavesUnimplementedHandlersToTheService(t *testing.T) {
	app := config.Application{
		ID:          "example-app",
		Environment: "production",
		Pipelines: []config.Pipeline{{
			Name:     "other",
			Handlers: []string{"some.other.handler"},
			Table:    "other_records",
		}},
	}
	handlers, closeSinks, err := NewHandlers(context.Background(), app)
	if err != nil {
		t.Fatalf("NewHandlers: %v", err)
	}
	if len(handlers) != 0 {
		t.Errorf("handlers = %v, want none for a name this build does not implement", handlers)
	}
	if err := closeSinks(); err != nil {
		t.Errorf("close: %v", err)
	}
}
