package audit

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOnlyAuditRecordsReachTheSink: the log keeps every line, the shared file keeps the actions alone.
func TestOnlyAuditRecordsReachTheSink(t *testing.T) {
	var primary, sink bytes.Buffer
	log := NewSinkLogger(&primary, &sink)

	log.Info("supervisor started")
	New(log).Record(nil, Event{Action: ActionTokenCreate, Outcome: OutcomeAllowed, User: "mark", Address: "local"})

	if !strings.Contains(primary.String(), "supervisor started") || !strings.Contains(primary.String(), `"action":"token-create"`) {
		t.Fatalf("the log lost a line:\n%s", primary.String())
	}
	if strings.Contains(sink.String(), "supervisor started") || !strings.Contains(sink.String(), `"action":"token-create"`) {
		t.Fatalf("the shared file should hold the audit record alone:\n%s", sink.String())
	}
}

// TestTheSinkIsOwnerOnlyAndSharedByAppend: the file is created 0600, and two writers opening it append
// rather than overwrite, so the service and a token command both land in it.
func TestTheSinkIsOwnerOnlyAndSharedByAppend(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	first, err := OpenSink(storage)
	if err != nil {
		t.Fatalf("OpenSink: %v", err)
	}
	second, err := OpenSink(storage)
	if err != nil {
		t.Fatalf("OpenSink second writer: %v", err)
	}
	defer first.Close()
	defer second.Close()

	New(NewSinkLogger(&bytes.Buffer{}, first)).Record(nil, Event{Action: ActionTokenCreate, Outcome: OutcomeAllowed, Address: "local"})
	New(NewSinkLogger(&bytes.Buffer{}, second)).Record(nil, Event{Action: ActionTokenRevoke, Outcome: OutcomeAllowed, Address: "local"})

	path := filepath.Join(filepath.Dir(storage), SinkFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("the audit file is %v; want owner-only", info.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Count(string(body), "\n") != 2 || !strings.Contains(string(body), "token-create") || !strings.Contains(string(body), "token-revoke") {
		t.Fatalf("two writers should leave two lines in one file:\n%s", body)
	}
}

// TestAnUnwritableSinkIsRefused: a sink that cannot be opened is an error, so the caller can refuse to act.
func TestAnUnwritableSinkIsRefused(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "gohorizon.db")
	if err := os.Mkdir(filepath.Join(filepath.Dir(storage), SinkFileName), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := OpenSink(storage); err == nil {
		t.Fatal("a directory where the audit file belongs was accepted as the sink")
	}
	if _, err := OpenSink(""); err == nil {
		t.Fatal("a sink with no storage path was accepted")
	}
}
