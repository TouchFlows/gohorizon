package audit

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// recordLine logs one event through a logger writing JSON to a buffer and returns the single
// line it produced, decoded.
func recordLine(t *testing.T, r *http.Request, event Event) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	New(slog.New(slog.NewJSONHandler(&buf, nil))).Record(r, event)
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("record is not one JSON line: %v\n%s", err, buf.String())
	}
	return line
}

func TestRecordWritesTheActionAndTheRequest(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/admin/workers/restart", nil)
	line := recordLine(t, r, Event{
		Action:  ActionWorkerRestart,
		Outcome: OutcomeAllowed,
		User:    "ops",
		Role:    "admin",
		Address: "192.0.2.10",
	})

	want := map[string]string{
		"msg":     "audit",
		"action":  ActionWorkerRestart,
		"outcome": OutcomeAllowed,
		"address": "192.0.2.10",
		"user":    "ops",
		"role":    "admin",
		"method":  http.MethodPost,
		"path":    "/api/admin/workers/restart",
	}
	for key, value := range want {
		if got := line[key]; got != value {
			t.Errorf("%s = %v, want %q", key, got, value)
		}
	}
}

func TestRecordOmitsAnActorThatIsNotThere(t *testing.T) {
	// A refused sign-in has only the name that was claimed. An empty user or role field would
	// read as an operator with a blank name, so the keys are absent rather than empty.
	line := recordLine(t, nil, Event{
		Action:  ActionSignIn,
		Outcome: OutcomeRefused,
		User:    "",
		Role:    "",
		Detail:  "unknown user",
	})

	for _, key := range []string{"user", "role", "method", "path"} {
		if _, present := line[key]; present {
			t.Errorf("%s present on a record with no such value: %v", key, line[key])
		}
	}
	if got := line["detail"]; got != "unknown user" {
		t.Errorf("detail = %v, want %q", got, "unknown user")
	}
}

func TestRecordWithoutALoggerDropsTheRecord(t *testing.T) {
	// A test or a command without a log gets a logger that drops records, not a panic on the
	// sign-in path.
	event := Event{Action: ActionSignOut, Outcome: OutcomeAllowed}
	var nilLogger *Logger
	nilLogger.Record(nil, event)
	New(nil).Record(nil, event)
}

func TestRecordAcceptsANilRequest(t *testing.T) {
	// A state change the service notices on its own has no request, and the line must still be
	// written without the method and path.
	line := recordLine(t, nil, Event{Action: ActionCapabilityChange, Outcome: OutcomeChanged, Detail: "read-only"})

	if line["action"] != ActionCapabilityChange || line["outcome"] != OutcomeChanged {
		t.Errorf("record = %v, want the capability change", line)
	}
	if _, present := line["method"]; present {
		t.Errorf("method present without a request: %v", line["method"])
	}
}
