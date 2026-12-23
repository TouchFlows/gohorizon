package process

import (
	"bytes"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// sleepingWorker starts a real process to stand in for an adopted worker. Its pid is the one the test
// signals, so every signal here reaches this process and nothing else.
func sleepingWorker(t *testing.T) (int, *exec.Cmd) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	// A worker is its own process-group leader, as the spawn helper makes it, so the SIGKILL to its group
	// reaches it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return cmd.Process.Pid, cmd
}

// waitExit reaps the process and returns the signal that ended it.
func waitExit(t *testing.T, cmd *exec.Cmd) syscall.Signal {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not end")
	}
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		t.Fatalf("the worker exited normally (%v), not by a signal", cmd.ProcessState)
	}
	return status.Signal()
}

// adoptedStopping returns a manager and an adopted instance for pid that is stopping. The probe confirms
// the pid only while confirmed is set, and fails with a transient error otherwise. The clock is clock.
func adoptedStopping(pid int, confirmed *atomic.Bool, clock *time.Time, grace time.Duration, logBuf *bytes.Buffer) (*Manager, *instance) {
	m := &Manager{
		spec: Spec{ShutdownGrace: grace},
		log:  slog.New(slog.NewTextHandler(logBuf, nil)),
		now:  func() time.Time { return *clock },
		probe: func(p int) (ProcInfo, error) {
			if !confirmed.Load() {
				return ProcInfo{}, errors.New("transient read error")
			}
			return ProcInfo{PID: p, StartTicks: 7}, nil
		},
	}
	inst := &instance{
		rec:           Record{PID: pid, StartTicks: 7, State: StateStopping},
		done:          make(chan struct{}),
		stoppingSince: *clock,
	}
	return m, inst
}

// A SIGTERM that is deferred because the pid could not be confirmed must start the grace when it goes out.
// Otherwise a probe that recovers after the grace would send SIGKILL in the same tick, and the worker would
// never get its grace to finish.
func TestDeferredSIGTERMStartsTheGraceAgain(t *testing.T) {
	pid, cmd := sleepingWorker(t)
	var confirmed atomic.Bool
	clock := time.Unix(1000, 0)
	var logBuf bytes.Buffer
	m, inst := adoptedStopping(pid, &confirmed, &clock, time.Second, &logBuf)

	m.signalTerm(inst) // the stop: the pid cannot be confirmed, so the SIGTERM is deferred
	if !inst.termPending {
		t.Fatal("the SIGTERM was not deferred while the pid was unconfirmed")
	}

	clock = clock.Add(1500 * time.Millisecond) // the grace has passed, and the probe still fails
	m.observeLocked(inst)
	if m.escalations != 0 {
		t.Fatalf("escalated while the pid was unconfirmed: %d", m.escalations)
	}

	confirmed.Store(true) // the probe recovers: the deferred SIGTERM goes out now
	m.observeLocked(inst)
	if sig := waitExit(t, cmd); sig != syscall.SIGTERM {
		t.Fatalf("the worker ended by %v, want SIGTERM: the grace was not started again", sig)
	}
	if m.escalations != 0 || inst.escalated {
		t.Fatalf("SIGKILL followed the deferred SIGTERM in the same tick: escalations=%d", m.escalations)
	}
}

// An escalation is counted once, after the SIGKILL goes out, and never twice for the same worker.
func TestEscalationIsCountedOnceAfterTheKill(t *testing.T) {
	pid, cmd := sleepingWorker(t)
	var confirmed atomic.Bool
	confirmed.Store(true)
	clock := time.Unix(1000, 0)
	var logBuf bytes.Buffer
	m, inst := adoptedStopping(pid, &confirmed, &clock, time.Second, &logBuf)

	// The stop was requested two seconds ago and the worker has not stopped: the grace (one second) is
	// over, so the first tick escalates. A second tick must not escalate again.
	inst.stoppingSince = clock.Add(-2 * time.Second)
	m.observeLocked(inst)
	m.observeLocked(inst)
	if m.escalations != 1 || !inst.escalated {
		t.Fatalf("escalations = %d, escalated = %v; want 1 and true", m.escalations, inst.escalated)
	}
	if sig := waitExit(t, cmd); sig != syscall.SIGKILL {
		t.Fatalf("the worker ended by %v, want SIGKILL", sig)
	}
}

// While a shutdown waits on an unconfirmed pid it says so once, not on every tick, and it says it again
// after the pid is confirmed and waits again.
func TestUnconfirmedPidIsReportedOncePerStreak(t *testing.T) {
	pid, cmd := sleepingWorker(t)
	var confirmed atomic.Bool
	clock := time.Unix(1000, 0)
	var logBuf bytes.Buffer
	m, inst := adoptedStopping(pid, &confirmed, &clock, time.Second, &logBuf)
	inst.stoppingSince = clock.Add(-2 * time.Second) // the grace has already passed

	for i := 0; i < 3; i++ {
		m.observeLocked(inst)
	}
	if n := strings.Count(logBuf.String(), "cannot be confirmed"); n != 1 {
		t.Fatalf("warnings during one streak = %d, want 1\n%s", n, logBuf.String())
	}

	confirmed.Store(true)
	m.observeLocked(inst) // confirmed: escalates, which ends the streak
	_ = waitExit(t, cmd)
	if n := strings.Count(logBuf.String(), "cannot be confirmed"); n != 1 {
		t.Fatalf("a confirmed pid was reported again: %d warnings", n)
	}
}
