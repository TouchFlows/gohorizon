//go:build rehearsal

package rehearsal

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// realSetup is one rehearsal of the real binary against this fixture's Redis and the shipped rules.
type realSetup struct {
	env    *env
	proxy  *proxy
	binary string
	config string
	base   string
}

// startRealSupervisor starts the stack, builds the command and runs it against the fixture
// application, on this rehearsal's Redis. The scrape interval is short because the gaps are about
// what the process records, not about scrape luck.
func startRealSupervisor(t *testing.T) *realSetup {
	t.Helper()
	appPort := freePort(t)
	base := "http://127.0.0.1:" + fmt.Sprint(appPort)
	e := startStack(t, 5*time.Second, "127.0.0.1:"+fmt.Sprint(appPort))
	// The supervisor and its workers reach Redis through this proxy, so the rehearsal's silence is
	// something the fixture performs and can undo, not a property of the machine.
	p := startProxy(t, e.redisAddr)
	return &realSetup{
		env:    e,
		proxy:  p,
		binary: buildBinary(t),
		config: writeSupervisorConfig(t, e.dir, p.addr(), "127.0.0.1:"+fmt.Sprint(appPort)),
		base:   base,
	}
}

func (r *realSetup) start(t *testing.T) *supervisor {
	t.Helper()
	s := startSupervisor(t, r.binary, r.config, r.proxy.addr())
	waitHealthy(t, r.base, s)
	return s
}

// waitHeld waits for the supervisor to own the pool, which is the state both gaps start from: an
// instance that never acquired the lock cannot lose it.
func (r *realSetup) waitHeld(t *testing.T) {
	t.Helper()
	r.env.waitFor(t, 30*time.Second, func() bool {
		held, ok := r.env.queryMaybe(t, "gohorizon_lock_held")
		return ok && held == 1
	}, "the supervisor never reported holding the lock")
}

// TestUnrecordableFencePagesWithoutTheRecord is the third gap: Redis stops confirming ownership, so
// the same Redis cannot hold the loss record. The fence still stops the workers and the process
// still exits with the loss error, but nothing durable says a loss happened — so the page has to be
// the unconfirmed-renewal rule, and the loss rule has to stay quiet (docs/adr/0004).
func TestUnrecordableFencePagesWithoutTheRecord(t *testing.T) {
	r := startRealSupervisor(t)
	s := r.start(t)
	r.waitHeld(t)

	// The outage that is also the reason the record cannot be written: the control plane accepts the
	// connection and never answers, so renewals time out rather than fail fast.
	r.proxy.silent.Store(true)

	r.env.waitFor(t, 45*time.Second, func() bool {
		state := r.env.alertState(t, "GoHorizonSupervisorLockUnconfirmed")
		return state == "pending" || state == "firing"
	}, "the unconfirmed-renewal alert never appeared on the silence")

	// The allowance runs out and the instance stops supervising; a successful exit would mean the
	// fence never fired.
	if err := s.wait(t, 120*time.Second); err == nil {
		t.Fatal("the supervisor exited successfully, want the supervisor lock lost error")
	}

	log := s.read(t)
	if !strings.Contains(log, "supervisor lock lost; stopping this instance's workers") {
		t.Errorf("the log has no fence line; %s says:\n%s", s.logPath, tail(t, s.logPath))
	}
	// The write is attempted and gives up: that attempt and its failure is the gap, not a silent
	// success.
	if !strings.Contains(log, "could not record the supervisor lock loss") {
		t.Errorf("the log has no failed record write; %s says:\n%s", s.logPath, tail(t, s.logPath))
	}

	// The record stayed at its startup value, so the loss rule cannot fire however long the silence
	// lasted: the values are the ones a deployment that never lost the lock publishes.
	if got, ok := r.env.queryMaybe(t, "gohorizon_lock_losses_total"); !ok || got != 0 {
		t.Errorf("lock losses = %v (present %v), want the record untouched at 0", got, ok)
	}
	if got, ok := r.env.queryMaybe(t, "gohorizon_lock_last_loss_timestamp_seconds"); !ok || got != 0 {
		t.Errorf("last loss = %v (present %v), want no recorded instant", got, ok)
	}
	if state := r.env.alertState(t, "GoHorizonSupervisorLockLost"); state != "" {
		t.Errorf("LockLost is %q, want none: the record it reads was never written", state)
	}
	if delivers := r.env.delivers.Load(); delivers == 0 {
		t.Error("Alertmanager delivered nothing: the unconfirmed-renewal page is the coverage this gap has")
	}

	// Redis, resumed, holds no record: the write's bytes stopped at the proxy, so nothing could land
	// even after the silence ended.
	r.proxy.silent.Store(false)
	if r.env.lossRecorded(t) {
		t.Error("a loss was recorded, want none: the control plane was silent for the whole write")
	}
}

// TestSIGKILLAtTheFenceLeavesNoRecord is the fourth gap: the fence fires, the record write starts
// beside the drain, and the process is killed before the write can land. Run joins the write when it
// returns, and a kill returns from nothing — so the restart has to read an empty record, and the
// only trace of the loss is that the target went down (docs/adr/0004).
func TestSIGKILLAtTheFenceLeavesNoRecord(t *testing.T) {
	r := startRealSupervisor(t)
	s := r.start(t)
	r.waitHeld(t)

	r.proxy.silent.Store(true)

	// The fence line is the instant the write starts; killing on it cuts the write off mid-attempt
	// rather than after it has had its retries.
	s.waitLog(t, "supervisor lock lost; stopping this instance's workers", 120*time.Second)
	s.kill(t)

	if signal, ok := exitSignal(s.waitErr); !ok || signal != syscall.SIGKILL {
		t.Errorf("exit = %v, want the SIGKILL this gap is about", s.waitErr)
	}
	log := s.read(t)
	if strings.Contains(log, "could not record the supervisor lock loss") {
		t.Error("the log says the record write failed, but a killed process never reaches that line")
	}
	if strings.Contains(log, "telemetry consumer stopped") {
		t.Error("the log has a drain line: the process was killed after its shutdown, not during it")
	}

	// The silence ended with the supervisor dead and its bytes never forwarded, so this is the
	// question with an answer: no record landed, and none can land later.
	r.proxy.silent.Store(false)
	if r.env.lossRecorded(t) {
		t.Error("a loss was recorded, want none: the write was cut off before it could land")
	}

	// The restart reads that empty record: no loss, no instant, and nothing for the loss rule to page
	// on. The loss is visible only as the target that went down.
	restarted := r.start(t)
	restarted.waitLog(t, "supervisor lock acquired", 60*time.Second)
	r.env.waitFor(t, 30*time.Second, func() bool {
		losses, ok := r.env.queryMaybe(t, "gohorizon_lock_losses_total")
		return ok && losses == 0
	}, "the restart never published an empty loss count")
	if got, ok := r.env.queryMaybe(t, "gohorizon_lock_last_loss_timestamp_seconds"); !ok || got != 0 {
		t.Errorf("last loss after the restart = %v (present %v), want no recorded instant", got, ok)
	}
	if state := r.env.alertState(t, "GoHorizonSupervisorLockLost"); state != "" {
		t.Errorf("LockLost is %q, want none after a restart with an empty record", state)
	}
}

// exitSignal reports the signal a process died from, which is the fact a SIGKILL rehearsal asserts
// instead of an exit code.
func exitSignal(err error) (syscall.Signal, bool) {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 0, false
	}
	status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		return 0, false
	}
	return status.Signal(), true
}
