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
