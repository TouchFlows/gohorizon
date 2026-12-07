package talkwalker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// payload builds an indicator payload; a nil field is left out, so the handler's own defaults apply.
func payload(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	base := map[string]any{"utc": 1700000000, "topic": "dash-widget", "value": map[string]any{"n": 1}}
	for k, v := range fields {
		if v == nil {
			delete(base, k)
			continue
		}
		base[k] = v
	}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return raw
}

func str(s string) *string { return &s }

func TestDecodeReadsTheDashboardAndWidgetFromTheTopic(t *testing.T) {
	row, err := decode(payload(t, nil))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if row.DashboardID == nil || *row.DashboardID != "dash" || row.WidgetID == nil || *row.WidgetID != "widget" {
		t.Fatalf("dashboard/widget = %v/%v, want dash/widget read from the topic", row.DashboardID, row.WidgetID)
	}
}

func TestDecodeKeepsTheDashboardAndWidgetTheProducerNamed(t *testing.T) {
	row, err := decode(payload(t, map[string]any{"dashboard": "d-9", "widget": "w-9"}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if *row.DashboardID != "d-9" || *row.WidgetID != "w-9" {
		t.Fatalf("dashboard/widget = %v/%v, want the producer's values", *row.DashboardID, *row.WidgetID)
	}
}

// A topic with more dashes keeps its first two parts, which is what the PHP writer's explode and
// array_pad did with it.
func TestDecodeReadsTheFirstTwoPartsOfAMultiDashTopic(t *testing.T) {
	row, err := decode(payload(t, map[string]any{"topic": "a-b-c"}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if *row.DashboardID != "a" || *row.WidgetID != "b" {
		t.Fatalf("dashboard/widget = %v/%v, want a/b", *row.DashboardID, *row.WidgetID)
	}
}

func TestDecodeLeavesTheWidgetEmptyForATopicWithoutADash(t *testing.T) {
	row, err := decode(payload(t, map[string]any{"topic": "single"}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if *row.DashboardID != "single" || row.WidgetID != nil {
		t.Fatalf("dashboard/widget = %v/%v, want single and no widget", *row.DashboardID, row.WidgetID)
	}
}

func TestDecodeStoresTheValueAsCompactJSON(t *testing.T) {
	row, err := decode(payload(t, map[string]any{"value": json.RawMessage(`{ "n" : 1 ,  "tags" : [ "a" ] }`)}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if row.Value != `{"n":1,"tags":["a"]}` {
		t.Fatalf("value = %q, want compact JSON", row.Value)
	}
}

func TestDecodeRefusesWhatNoRowCanHold(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	multibyte := strings.Repeat("é", 255) // 255 characters, 510 bytes: the table counts characters
	cases := []struct {
		name    string
		fields  map[string]any
		wantErr bool
	}{
		{name: "a negative utc", fields: map[string]any{"utc": -1}, wantErr: true},
		{name: "no topic", fields: map[string]any{"topic": ""}, wantErr: true},
		{name: "a topic one character too long", fields: map[string]any{"topic": long(256)}, wantErr: true},
		{name: "a topic of 255 multi-byte characters", fields: map[string]any{"topic": multibyte}, wantErr: false},
		{name: "a title one character too long", fields: map[string]any{"title": long(101)}, wantErr: true},
		{name: "a source one character too long", fields: map[string]any{"source": long(101)}, wantErr: true},
		{name: "no value", fields: map[string]any{"value": nil}, wantErr: true},
		{name: "a dashboard one character too long", fields: map[string]any{"dashboard": long(256)}, wantErr: true},
		{name: "a value that is JSON null", fields: map[string]any{"value": json.RawMessage("null")}, wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decode(payload(t, tc.fields))
			if tc.wantErr && err == nil {
				t.Fatal("decode accepted a payload the table cannot hold")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("decode refused a payload the table holds: %v", err)
			}
		})
	}
}

// recordingSink keeps each row it is asked to write, and can be told to fail.
type recordingSink struct {
	rows []Row
	err  error
}

func (s *recordingSink) Upsert(_ context.Context, row Row) error {
	s.rows = append(s.rows, row)
	return s.err
}

func TestHandleWritesTheDerivedRowAndPropagatesTheSinkError(t *testing.T) {
	sink := &recordingSink{}
	handler := Handler{Sink: sink}
	envelope := jobs.Envelope{Payload: payload(t, nil)}
	if err := handler.Handle(context.Background(), envelope); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(sink.rows) != 1 || sink.rows[0].Topic != "dash-widget" || sink.rows[0].UTC != 1700000000 {
		t.Fatalf("rows = %+v, want the one derived row", sink.rows)
	}

	sink.err = errors.New("database is down")
	if err := handler.Handle(context.Background(), envelope); err == nil {
		t.Fatal("Handle returned nil for a failed write; the delivery would be acknowledged without its row")
	}
}

func TestHandleRefusesAPayloadBeforeItReachesTheSink(t *testing.T) {
	sink := &recordingSink{}
	handler := Handler{Sink: sink}
	bad := jobs.Envelope{Payload: payload(t, map[string]any{"topic": ""})}
	if err := handler.Handle(context.Background(), bad); err == nil {
		t.Fatal("Handle accepted a payload with no topic")
	}
	if len(sink.rows) != 0 {
		t.Fatalf("the sink received %d rows for a refused payload", len(sink.rows))
	}
	if err := (Handler{}).Handle(context.Background(), jobs.Envelope{Payload: payload(t, nil)}); err == nil {
		t.Fatal("a handler with no sink accepted a payload")
	}
}

func TestValidatePayloadAgreesWithDecode(t *testing.T) {
	handler := Handler{Sink: &recordingSink{}}
	if err := handler.ValidatePayload(payload(t, nil)); err != nil {
		t.Fatalf("ValidatePayload refused a valid payload: %v", err)
	}
	if err := handler.ValidatePayload(payload(t, map[string]any{"utc": -5})); err == nil {
		t.Fatal("ValidatePayload accepted a negative utc")
	}
}

// The upsert keys on topic and keeps created_at: a redelivery must refresh the result without
// rewriting when the row was first created.
func TestUpsertStatementKeysOnTopicAndKeepsCreatedAt(t *testing.T) {
	query, err := upsertStatement("clouds")
	if err != nil {
		t.Fatalf("upsertStatement: %v", err)
	}
	if !strings.Contains(query, "ON DUPLICATE KEY UPDATE") {
		t.Fatalf("statement has no upsert: %s", query)
	}
	if strings.Contains(query, "created_at = VALUES(created_at)") {
		t.Fatal("the upsert rewrites created_at on a redelivery")
	}
	if _, err := upsertStatement("clouds; DROP TABLE users"); err == nil {
		t.Fatal("upsertStatement accepted a table name that is not a bare identifier")
	}
}
