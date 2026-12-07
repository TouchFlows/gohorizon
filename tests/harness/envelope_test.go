package harness

import (
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// TestEnvelopesDecodeAsTheConformanceCasesExpect checks each builder against the reader the service
// uses, so a case the harness publishes is the case it says it is. Application, pipeline and handler
// checks happen in the runner and are covered by the harness run, not here.
func TestEnvelopesDecodeAsTheConformanceCasesExpect(t *testing.T) {
	valid := Envelope("job-1", "key-1", Record("feed", "r-1", map[string]any{"n": 1}))
	long := strings.Repeat("x", 129)

	cases := []struct {
		name     string
		envelope map[string]any
		decodes  bool
	}{
		{name: "a valid v1 envelope", envelope: valid, decodes: true},
		{name: "protocol_version other than 1", envelope: With(valid, map[string]any{"protocol_version": 2}), decodes: false},
		{name: "a job_id over 128 bytes", envelope: With(valid, map[string]any{"job_id": long}), decodes: false},
		{name: "an empty handler", envelope: With(valid, map[string]any{"handler": ""}), decodes: false},
		{name: "an unknown field is ignored", envelope: With(valid, map[string]any{"debug_note": "kept out of v1"}), decodes: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := Marshal(tc.envelope)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			_, err = jobs.Decode(body)
			if tc.decodes && err != nil {
				t.Fatalf("Decode refused a case that should decode: %v", err)
			}
			if !tc.decodes && err == nil {
				t.Fatal("Decode accepted a case that should be refused")
			}
		})
	}
}

// TestRecordCarriesTheFieldsTheSinkRequires keeps the producer's payload to the shape the
// provider.fetch-and-store schema names (§7): source and record_id as strings, data as an object.
func TestRecordCarriesTheFieldsTheSinkRequires(t *testing.T) {
	record := Record("feed", "r-1", map[string]any{"n": 1})
	for _, key := range []string{"source", "record_id", "data"} {
		if _, ok := record[key]; !ok {
			t.Errorf("Record has no %q", key)
		}
	}
}
