package process

import (
	"errors"

	"sync/atomic"
	"testing"
	"time"
)

// A probe that always fails is what every non-Linux build has, and what a /proc mounted with hidepid
// does to processes of other accounts. A worker started under it must still stop: its signals must not
// depend on a read that cannot succeed.
func TestWorkerWithAProbeThatAlwaysFailsStillStopsCleanly(t *testing.T) {
	spec := helperSpec(t, "run", 1, 2*time.Second, 50*time.Millisecond)
	spec.Probe = func(int) (ProcInfo, error) { return ProcInfo{}, errors.New("probe unavailable") }
	manager, cancel, done := startManager(t, spec)

	waitFor(t, 5*time.Second, func() bool { return manager.Snapshot().Running == 1 }, "running worker")
	pid := manager.Snapshot().Workers[0].PID

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("manager did not stop: the worker was not signalled")
	}
	if stats := manager.Snapshot(); stats.Escalations != 0 {
		t.Errorf("escalations = %d: the worker should have honoured SIGTERM", stats.Escalations)
	}
	if _, err := Probe(pid); !errors.Is(err, ErrProcessGone) {
		t.Errorf("worker pid %d still exists after stop: %v", pid, err)
	}
}

// A probe that fails once, at spawn, must not leave the worker without a start time for the rest of its
// life: the start time is filled in on a later tick, so a restart can still match and adopt the worker.
func TestStartTimeIsFilledInWhenTheSpawnReadFailed(t *testing.T) {
	spec := helperSpec(t, "run", 1, 2*time.Second, 50*time.Millisecond)
	var calls atomic.Int32
	spec.Probe = func(pid int) (ProcInfo, error) {
		if calls.Add(1) == 1 {
			return ProcInfo{}, errors.New("transient read error at spawn")
		}
		return Probe(pid)
	}
	manager, cancel, done := startManager(t, spec)
	defer func() { cancel(); <-done }()

	waitFor(t, 5*time.Second, func() bool { return manager.Snapshot().Running == 1 }, "running worker")
	waitFor(t, 5*time.Second, func() bool {
		snap := manager.Snapshot()
		return len(snap.Workers) == 1 && snap.Workers[0].StartTicks != 0
	}, "the start time to be read on a later tick")
}

// An adopted worker whose pid cannot be read this time is not an exit: a transient read error must not
// end the worker and start a duplicate. A pid that is gone, or reused, is.
func TestAdoptedStateClassifiesTransientReadsApart(t *testing.T) {
	rec := Record{PID: 4242, StartTicks: 7}
	transient := &Manager{probe: func(int) (ProcInfo, error) { return ProcInfo{}, errors.New("EMFILE") }}
	if got := transient.adoptedState(rec); got != adoptedTransient {
		t.Errorf("a transient read = %v, want adoptedTransient", got)
	}
	gone := &Manager{probe: func(int) (ProcInfo, error) { return ProcInfo{}, ErrProcessGone }}
	if got := gone.adoptedState(rec); got != adoptedGone {
		t.Errorf("a gone pid = %v, want adoptedGone", got)
	}
	reused := &Manager{probe: func(pid int) (ProcInfo, error) { return ProcInfo{PID: pid, StartTicks: 99}, nil }}
	if got := reused.adoptedState(rec); got != adoptedGone {
		t.Errorf("a reused pid = %v, want adoptedGone", got)
	}
	owned := &Manager{probe: func(pid int) (ProcInfo, error) { return ProcInfo{PID: pid, StartTicks: 7}, nil }}
	if got := owned.adoptedState(rec); got != adoptedOwned {
		t.Errorf("the recorded process = %v, want adoptedOwned", got)
	}

}
