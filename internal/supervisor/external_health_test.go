package supervisor

import (
	"errors"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/health"
)

func TestExternalWorkerRowReportsFreshnessNotStatus(t *testing.T) {
	now := time.Unix(1763600100, 0)
	fresh := now.Add(-10 * time.Second)
	stale := now.Add(-health.HeartbeatStale - time.Second)

	cases := []struct {
		name  string
		at    time.Time
		found bool
		err   error
		alive bool
		last  int64
		clip  bool
	}{
		{name: "a fresh heartbeat is alive", at: fresh, found: true, alive: true, last: fresh.Unix()},
		{name: "a stale heartbeat is not alive", at: stale, found: true, alive: false, last: stale.Unix()},
		{name: "no heartbeat was ever written", found: false},
		{name: "a read that failed is not alive", err: errors.New("dial tcp: refused"), clip: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := externalWorkerRow("example-app", "ingest-worker", tc.at, tc.found, tc.err, now)
			if row.Application != "example-app" || row.Pipeline != "ingest-worker" {
				t.Errorf("identity = %q/%q", row.Application, row.Pipeline)
			}
			if row.Alive != tc.alive {
				t.Errorf("alive = %v, want %v", row.Alive, tc.alive)
			}
			if row.LastHeartbeatAt != tc.last {
				t.Errorf("last heartbeat = %d, want %d", row.LastHeartbeatAt, tc.last)
			}
			if tc.clip != (row.LastError != "") {
				t.Errorf("last error = %q, want an error to be reported: %v", row.LastError, tc.clip)
			}
		})
	}
}
