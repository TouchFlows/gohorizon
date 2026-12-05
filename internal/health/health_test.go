package health

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestEachCountSaysTheWindowItCovers is the payload's half of the job plane: the three counts no
// longer share a window, so each one is printed with the one it covers and a reader does not take
// a lifetime total for a rate beside this run's (docs/adr/0015).
func TestEachCountSaysTheWindowItCovers(t *testing.T) {
	body, err := json.Marshal(Report{Jobs: []JobPipeline{{
		Pipeline:  "provider-ingestion",
		Handled:   Lifetime(9),
		Failed:    SinceStart(2),
		Discarded: Lifetime(1),
	}}})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	for _, want := range []string{
		`"handled":{"total":9,"window":"lifetime"}`,
		`"failed":{"total":2,"window":"process"}`,
		`"discarded":{"total":1,"window":"lifetime"}`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("payload = %s, want %s", body, want)
		}
	}
}

// TestUnreportedQueueDepthIsNullNotZero pins the queue contract: a count the driver cannot
// report is null, because zero would read as an empty queue.
func TestUnreportedQueueDepthIsNullNotZero(t *testing.T) {
	body, err := json.Marshal(QueueDepth{Queue: "default"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	for _, want := range []string{`"pending":null`, `"reserved":null`, `"delayed":null`, `"oldest_pending_at":null`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("payload = %s, want %s", body, want)
		}
	}
}

// TestDeadLetterBacklogIsAbsentWhenUnread pins that a backlog Redis could not answer is omitted
// rather than printed as zero, and that a backlog it did answer says it is a current count.
func TestDeadLetterBacklogIsAbsentWhenUnread(t *testing.T) {
	unread, err := json.Marshal(JobPipeline{Pipeline: "provider-ingestion"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(unread), "dead_letter_backlog") {
		t.Errorf("payload = %s, want no dead_letter_backlog key", unread)
	}

	backlog := Current(4)
	read, err := json.Marshal(JobPipeline{Pipeline: "provider-ingestion", DeadLetterBacklog: &backlog})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if want := `"dead_letter_backlog":{"total":4,"window":"current"}`; !strings.Contains(string(read), want) {
		t.Errorf("payload = %s, want %s", read, want)
	}
}
