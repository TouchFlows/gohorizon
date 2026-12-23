package process

import (
	"errors"
	"testing"
)

// The pid check decides whether a signal may go to an adopted pid. These tests use a fake probe, so no
// signal is ever sent.
func TestAdoptedPIDMustKeepTheRecordedStartTime(t *testing.T) {
	probeAt := func(ticks uint64) func(int) (ProcInfo, error) {
		return func(pid int) (ProcInfo, error) { return ProcInfo{PID: pid, StartTicks: ticks}, nil }
	}
	rec := Record{PID: 42, StartTicks: 1000}
	if m := (&Manager{probe: probeAt(1000)}); m.adoptedState(rec) != adoptedOwned {
		t.Fatal("the recorded process was not recognised")
	}
	if m := (&Manager{probe: probeAt(2000)}); m.adoptedState(rec) == adoptedOwned {
		t.Fatal("a reused pid (different start time) was taken for the worker")
	}
	gone := func(int) (ProcInfo, error) { return ProcInfo{}, ErrProcessGone }
	if m := (&Manager{probe: gone}); m.adoptedState(rec) == adoptedOwned {
		t.Fatal("a pid that no longer exists was taken for the worker")
	}
	failing := func(int) (ProcInfo, error) { return ProcInfo{}, errors.New("unreadable") }
	if m := (&Manager{probe: failing}); m.adoptedState(rec) == adoptedOwned {
		t.Fatal("an unreadable pid was signalled as the worker")
	}
}
