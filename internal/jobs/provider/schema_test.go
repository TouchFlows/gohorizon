package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// schemaDir is the handler's published payload schema and its fixtures (design §10.10).
var schemaDir = filepath.Join("..", "..", "..", "pkg", "jobs", "schemas", HandlerName)

// recordingSink keeps what the handler stores, so a fixture that the handler accepts can be seen
// to reach the sink with the fields the schema promised.
type recordingSink struct {
	records []Record
}

func (s *recordingSink) Store(_ context.Context, record Record) error {
	s.records = append(s.records, record)
	return nil
}

func loadPayloadSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	file, err := os.Open(filepath.Join(schemaDir, "v1.json"))
	if err != nil {
		t.Fatalf("open the payload schema: %v", err)
	}
	defer func() { _ = file.Close() }()

	doc, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		t.Fatalf("parse the payload schema: %v", err)
	}
	compiler := jsonschema.NewCompiler()
	// format is an annotation unless asserted, and the timestamp format is part of the contract.
	compiler.AssertFormat()
	if err := compiler.AddResource("provider.fetch-and-store.v1.json", doc); err != nil {
		t.Fatalf("add the payload schema: %v", err)
	}
	schema, err := compiler.Compile("provider.fetch-and-store.v1.json")
	if err != nil {
		t.Fatalf("compile the payload schema: %v", err)
	}
	return schema
}

func fixtures(t *testing.T, kind string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(schemaDir, "fixtures", kind))
	if err != nil {
		t.Fatalf("read the %s fixtures: %v", kind, err)
	}
	found := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(schemaDir, "fixtures", kind, entry.Name()))
		if err != nil {
			t.Fatalf("read fixture %s: %v", entry.Name(), err)
		}
		found[entry.Name()] = raw
	}
	if len(found) == 0 {
		t.Fatalf("no %s fixtures in %s", kind, schemaDir)
	}
	return found
}

// handle runs one payload through the handler, as the runner would, and reports what the sink saw.
func handle(payload []byte) (*recordingSink, error) {
	sink := &recordingSink{}
	handler := FetchAndStore{Sink: sink}
	err := handler.Handle(context.Background(), jobs.Envelope{
		ProtocolVersion: jobs.Version,
		JobID:           "01JTESTFIXTURE00000000000000",
		IdempotencyKey:  "provider-a:record:12345",
		Payload:         json.RawMessage(payload),
	})
	return sink, err
}

// TestEveryValidFixtureIsAcceptedByTheSchemaAndTheHandler: a payload the schema promises is one the
// handler stores, and a producer validating against the schema never sends the handler a surprise.
func TestEveryValidFixtureIsAcceptedByTheSchemaAndTheHandler(t *testing.T) {
	schema := loadPayloadSchema(t)
	for name, raw := range fixtures(t, "valid") {
		t.Run(name, func(t *testing.T) {
			instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			if err := schema.Validate(instance); err != nil {
				t.Fatalf("schema refused a valid fixture: %v", err)
			}
			sink, err := handle(raw)
			if err != nil {
				t.Fatalf("handler refused a valid fixture: %v", err)
			}
			if len(sink.records) != 1 {
				t.Fatalf("sink stored %d records, want 1", len(sink.records))
			}
		})
	}
}

// TestEveryInvalidFixtureIsRefusedByTheSchemaAndTheHandler: an invalid payload is refused at both
// ends. The schema refuses it before it is published; the handler refuses it when it runs.
func TestEveryInvalidFixtureIsRefusedByTheSchemaAndTheHandler(t *testing.T) {
	schema := loadPayloadSchema(t)
	for name, raw := range fixtures(t, "invalid") {
		t.Run(name, func(t *testing.T) {
			instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			if err := schema.Validate(instance); err == nil {
				t.Fatal("schema accepted an invalid fixture")
			}
			sink, err := handle(raw)
			if err == nil {
				t.Fatal("handler accepted an invalid fixture")
			}
			if len(sink.records) != 0 {
				t.Fatalf("sink stored %d records for an invalid payload, want none", len(sink.records))
			}
		})
	}
}

// TestTheSchemaCountsCharactersWhereTheHandlerCountsBytes documents a known limit of JSON Schema:
// maxLength counts characters, and the handler's bound counts bytes. 101 two-byte characters are 101
// characters, which the schema allows, and 202 bytes, which the handler refuses. The runner's check
// stays authoritative, so the schema cannot be the only guard for a byte bound.
func TestTheSchemaCountsCharactersWhereTheHandlerCountsBytes(t *testing.T) {
	schema := loadPayloadSchema(t)
	source := strings.Repeat("é", 101)
	raw := []byte(`{"source":"` + source + `","record_id":"12345","data":{}}`)

	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("parse payload: %v", err)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("schema refused 101 characters, which its maxLength of 200 allows: %v", err)
	}
	if _, err := handle(raw); err == nil {
		t.Fatal("handler accepted a source of 202 bytes, past its 200-byte bound")
	}
}
