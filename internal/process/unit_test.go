package process

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeUnit is a stand-in for systemctl whose unit state is files in a directory:
//
//	state       one word: active, activating, deactivating, inactive, failed, missing, masked,
//	            badsetting, err (show exits 1), slowerr (show takes a second, then exits 1)
//	nrestarts   systemd's automatic-restart counter (optional, default 0)
//	startfail   when present, start exits 1 with a refusal and leaves the state alone
//	result      optional value for systemd's Result property (default: success)
//	slowstart   when present, start takes a second before it runs
//
// Every start and stop is appended to log.
type fakeUnit struct {
	dir   string
	state string
	log   string
}

func newFakeUnit(t *testing.T, initial string) (*fakeUnit, string) {
	t.Helper()
	dir := t.TempDir()
	f := &fakeUnit{dir: dir, state: filepath.Join(dir, "state"), log: filepath.Join(dir, "log")}
	f.set(t, initial)
	bin := filepath.Join(dir, "systemctl")
	script := `#!/bin/sh
d="` + dir + `"
s=$(cat "$d/state")
case "$1" in
  show)
    if [ "$s" = err ]; then echo "fake show failed" >&2; exit 1; fi
    if [ "$s" = slowerr ]; then sleep 1; echo "fake show failed late" >&2; exit 1; fi
    if [ "$s" = slow ]; then sleep 1; s=inactive; fi
    n=$(cat "$d/nrestarts" 2>/dev/null || echo 0)
    L=loaded; A=$s; S=dead; R=success; LE=
    case "$s" in
      active) S=running ;;
      activating) S=start ;;
      deactivating) S=stop-sigterm ;;
      failed) S=failed; R=exit-code ;;
      missing) L=not-found; A=inactive ;;
      masked) L=masked; A=inactive ;;
      badsetting) L=bad-setting; A=inactive; LE="Unit has a bad setting" ;;
    esac
    if [ -f "$d/result" ]; then R=$(cat "$d/result"); fi
    printf 'LoadState=%s\nLoadError=%s\nActiveState=%s\nSubState=%s\nResult=%s\nNRestarts=%s\n' "$L" "$LE" "$A" "$S" "$R" "$n"
    ;;
  start)
    echo start >> "$d/log"
    if [ -f "$d/slowstart" ]; then sleep 1; fi
    if [ -f "$d/startfail" ]; then echo "Interactive authentication required." >&2; exit 1; fi
    echo active > "$d/state"
    ;;
  stop)
    echo stop >> "$d/log"
    echo inactive > "$d/state"
    ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f, bin
}

func (f *fakeUnit) set(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(f.state, []byte(state+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeUnit) starts(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "start")
}

func (f *fakeUnit) stops(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "stop")
}

// run watches the unit for d, running between at the midpoint, and returns the final status.
func run(t *testing.T, bin string, d time.Duration, stopOnExit bool, between func()) UnitStatus {
	t.Helper()
	unit, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond, StopOnExit: stopOnExit})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	done := make(chan struct{})
	go func() { unit.Run(ctx); close(done) }()
	if between != nil {
		time.Sleep(d / 2)
		between()
	}
	<-done
	return unit.Status()
}

func TestNewUnitRefusesWhatIsNotOnePlainService(t *testing.T) {
	for _, name := range []string{"", "worker", "worker.timer", "worker@.service", "worker@1.service", "../x.service", "a b.service"} {
		if _, err := NewUnit(UnitSpec{Name: name}); err == nil {
			t.Errorf("NewUnit(%q) accepted", name)
		}
	}
	if _, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: "systemctl"}); err == nil {
		t.Error("relative systemctl path accepted")
	}
}

func TestAdoptingARunningUnitNeverRestartsIt(t *testing.T) {
	f, bin := newFakeUnit(t, "active")
	st := run(t, bin, 150*time.Millisecond, false, nil)
	if f.starts(t) != 0 || f.stops(t) != 0 {
		t.Fatalf("adopted unit was started or stopped: starts=%d stops=%d", f.starts(t), f.stops(t))
	}
	if st.Broken || st.Starts != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestInactiveAtStartupIsStartedOnceAndStaysUpAcrossAnOperatorStop(t *testing.T) {
	f, bin := newFakeUnit(t, "inactive")
	st := run(t, bin, 300*time.Millisecond, false, func() { f.set(t, "inactive") })
	if f.starts(t) != 1 {
		t.Fatalf("starts = %d, want exactly 1", f.starts(t))
	}
	if st.Starts != 1 || st.ActiveState != "inactive" {
		t.Fatalf("status = %+v", st)
	}
}

func TestOperatorStopOfAUnitRunningAtStartupIsRespected(t *testing.T) {
	// The second review's HIGH case: the unit was already running when GoHorizon started. Stopping it
	// must not be undone by a start.
	f, bin := newFakeUnit(t, "active")
	st := run(t, bin, 400*time.Millisecond, false, func() { f.set(t, "inactive") })
	if f.starts(t) != 0 {
		t.Fatalf("operator stop undone: %d starts", f.starts(t))
	}
	if st.Broken || !strings.Contains(st.Note, "stopped outside GoHorizon") {
		t.Fatalf("stop not reported as an outside stop: %+v", st)
	}
}

func TestFailedAtStartupIsNeverStartedEvenAfterAReset(t *testing.T) {
	f, bin := newFakeUnit(t, "failed")
	st := run(t, bin, 300*time.Millisecond, false, func() { f.set(t, "inactive") }) // systemctl reset-failed
	if f.starts(t) != 0 {
		t.Fatalf("failed unit started after a reset: %d starts", f.starts(t))
	}
	if !strings.Contains(st.Note, "will not start") {
		t.Fatalf("note = %q", st.Note)
	}
}

func TestDeactivatingAtStartupIsNotStarted(t *testing.T) {
	f, bin := newFakeUnit(t, "deactivating")
	run(t, bin, 150*time.Millisecond, false, nil)
	if f.starts(t) != 0 {
		t.Fatalf("deactivating unit started: %d starts", f.starts(t))
	}
}

func TestNotInstalledAtStartupIsNotStartedWhenItAppears(t *testing.T) {
	f, bin := newFakeUnit(t, "missing")
	st := run(t, bin, 300*time.Millisecond, false, func() { f.set(t, "inactive") }) // installed later
	if f.starts(t) != 0 {
		t.Fatalf("unit started after it appeared: %d starts", f.starts(t))
	}
	if st.Broken {
		t.Fatalf("installed unit still reported broken: %+v", st)
	}
}

func TestRefusedStartIsKeptAndReportedAsBroken(t *testing.T) {
	f, bin := newFakeUnit(t, "inactive")
	if err := os.WriteFile(filepath.Join(f.dir, "startfail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	st := run(t, bin, 300*time.Millisecond, false, nil)
	if f.starts(t) != 1 {
		t.Fatalf("refused start retried: %d starts, want 1", f.starts(t))
	}
	if !st.Broken || !strings.Contains(st.BrokenReason, "start failed") || !strings.Contains(st.LastError, "authentication") {
		t.Fatalf("refusal not kept: %+v", st)
	}
	if strings.Contains(st.Note, "stopped outside") {
		t.Fatalf("a refused start was reported as an outside stop: %q", st.Note)
	}
}

func TestFailureAfterGoHorizonsStartIsNotRestarted(t *testing.T) {
	f, bin := newFakeUnit(t, "inactive")
	st := run(t, bin, 300*time.Millisecond, false, func() { f.set(t, "failed") })
	if f.starts(t) != 1 {
		t.Fatalf("starts = %d, want the one startup start only", f.starts(t))
	}
	if !st.Broken || !strings.Contains(st.BrokenReason, "failed") {
		t.Fatalf("failure not reported: %+v", st)
	}
}

func TestMaskedAndBadSettingUnitsAreBrokenAndNotStarted(t *testing.T) {
	for _, state := range []string{"masked", "badsetting"} {
		f, bin := newFakeUnit(t, state)
		st := run(t, bin, 150*time.Millisecond, false, nil)
		if f.starts(t) != 0 {
			t.Errorf("%s unit started", state)
		}
		if !st.Broken {
			t.Errorf("%s unit not reported broken: %+v", state, st)
		}
	}
}

func TestUnreadableUnitIsBroken(t *testing.T) {
	_, bin := newFakeUnit(t, "err")
	st := run(t, bin, 150*time.Millisecond, false, nil)
	if !st.Broken || st.BrokenReason == "" || st.LastError == "" {
		t.Fatalf("unreadable unit not reported: %+v", st)
	}
}

func TestShutdownDuringAReadRecordsNoError(t *testing.T) {
	// The shutdown cancels the watch while a read is in flight and the read fails. That failure says
	// nothing about the unit, so it must not be recorded.
	_, bin := newFakeUnit(t, "slowerr")
	unit, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: bin, Poll: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { unit.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond) // the first read is in flight and will fail after a second
	cancel()
	cancel()
	<-done
	if st := unit.Status(); st.LastError != "" || st.Broken {
		t.Fatalf("shutdown recorded a failure: %+v", st)
	}
}

func TestCrashLoopIsBrokenWithinTheWindowOnly(t *testing.T) {
	unit, err := NewUnit(UnitSpec{Name: "worker.service"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	unit.trackRestarts(0, "exit-code", start)
	unit.trackRestarts(1, "exit-code", start.Add(time.Minute))
	unit.trackRestarts(2, "exit-code", start.Add(2*time.Minute))
	unit.trackRestarts(3, "exit-code", start.Add(3*time.Minute))
	if !unit.crashLooping() {
		t.Fatal("three restarts in the window not flagged")
	}
	// Eleven minutes later the earlier restarts have aged out of the window.
	unit.trackRestarts(3, "exit-code", start.Add(11*time.Minute))
	if unit.crashLooping() {
		t.Fatal("old restarts still counted after the window")
	}
}

func TestCounterResetStartsTheCrashWindowAgain(t *testing.T) {
	unit, err := NewUnit(UnitSpec{Name: "worker.service"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	unit.trackRestarts(5, "exit-code", at)
	unit.trackRestarts(0, "exit-code", at.Add(time.Second)) // systemd reset the counter
	unit.trackRestarts(2, "exit-code", at.Add(2*time.Second))
	if unit.crashLooping() {
		t.Fatal("a reset counter was counted as restarts")
	}
}

func TestStopOnExitStopsTheUnitOnlyWhenConfigured(t *testing.T) {
	f, bin := newFakeUnit(t, "active")
	run(t, bin, 100*time.Millisecond, true, nil)
	if f.stops(t) != 1 {
		t.Fatalf("stops = %d with StopOnExit", f.stops(t))
	}
	g, bin2 := newFakeUnit(t, "active")
	run(t, bin2, 100*time.Millisecond, false, nil)
	if g.stops(t) != 0 {
		t.Fatalf("unit stopped at exit without StopOnExit")
	}
}

// observeOnce takes readings through observe, the way Run does, until the readings stop.
func observeOnce(t *testing.T, bin string, ctx context.Context) *Unit {
	t.Helper()
	unit, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: bin, Poll: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	unit.observe(ctx)
	return unit
}

func TestRestartHistoryBeforeAdoptionIsNotACrashLoop(t *testing.T) {
	// A healthy unit that already restarted five times, all before GoHorizon adopted it.
	f, bin := newFakeUnit(t, "active")
	if err := os.WriteFile(filepath.Join(f.dir, "nrestarts"), []byte("5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := run(t, bin, 200*time.Millisecond, false, nil)
	if st.Broken || st.Restarts != 5 {
		t.Fatalf("healthy unit with restart history reported as broken: %+v", st)
	}
	if f.starts(t) != 0 {
		t.Fatalf("adopted unit started: %d", f.starts(t))
	}
}

func TestRestartsAfterCleanExitsAreNotACrashLoop(t *testing.T) {
	// Restart=always restarts a worker that exits 0. Those restarts do not count as a crash loop.
	f, bin := newFakeUnit(t, "active")
	if err := os.WriteFile(filepath.Join(f.dir, "result"), []byte("success\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := run(t, bin, 500*time.Millisecond, false, func() {
		for i := 1; i <= 5; i++ {
			_ = os.WriteFile(filepath.Join(f.dir, "nrestarts"), []byte(strconv.Itoa(i)+"\n"), 0o644)
			time.Sleep(20 * time.Millisecond)
		}
	})
	if st.Broken || st.Restarts != 5 {
		t.Fatalf("clean-exit restarts reported as a crash loop: %+v", st)
	}
}

func TestRestartsAfterFailuresAreACrashLoop(t *testing.T) {
	f, bin := newFakeUnit(t, "active")
	if err := os.WriteFile(filepath.Join(f.dir, "result"), []byte("exit-code\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := run(t, bin, 500*time.Millisecond, false, func() {
		for i := 1; i <= 3; i++ {
			_ = os.WriteFile(filepath.Join(f.dir, "nrestarts"), []byte(strconv.Itoa(i)+"\n"), 0o644)
			time.Sleep(20 * time.Millisecond)
		}
	})
	if !st.Broken || !strings.Contains(st.BrokenReason, "crash loop") {
		t.Fatalf("failure restarts not reported as a crash loop: %+v", st)
	}
}

func TestShutdownBeforeTheFirstReadingNeverStartsTheUnit(t *testing.T) {
	f, bin := newFakeUnit(t, "inactive")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	observeOnce(t, bin, ctx)
	if f.starts(t) != 0 {
		t.Fatalf("unit started during shutdown: %d starts", f.starts(t))
	}
}

func TestStatusIsNotBlockedWhileTheStartRuns(t *testing.T) {
	// A slow start must not hold the lock that Status (health and metrics) needs.
	f, bin := newFakeUnit(t, "inactive")
	if err := os.WriteFile(filepath.Join(f.dir, "slowstart"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	unit, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: bin, Poll: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { unit.observe(context.Background()); close(done) }()
	time.Sleep(300 * time.Millisecond) // the start is running now
	began := time.Now()
	st := unit.Status()
	if waited := time.Since(began); waited > 200*time.Millisecond {
		t.Fatalf("Status waited %s behind a start", waited)
	}
	if !strings.Contains(st.Note, "starting") {
		t.Fatalf("note during start = %q", st.Note)
	}
	<-done
	if got := unit.Status(); got.Starts != 1 || got.Broken {
		t.Fatalf("after start: %+v", got)
	}
}

func TestTheReadingAfterAStartDoesNotClaimTheUnitIsInactive(t *testing.T) {
	// The reading that caused the start was taken before it, so it must not label the unit inactive.
	_, bin := newFakeUnit(t, "inactive")
	unit := observeOnce(t, bin, context.Background())
	st := unit.Status()
	if strings.Contains(st.Note, "will not start it again") {
		t.Fatalf("note after own start = %q", st.Note)
	}
	if !strings.Contains(st.Note, "started by GoHorizon") {
		t.Fatalf("note after own start = %q", st.Note)
	}
}

func TestManyRestartsAfterSuccessfulReadingsAreRestartingOften(t *testing.T) {
	// systemd reports Result success when it restarts a unit, so the failure count can miss a fast loop.
	// The all-restarts limit still reports it.
	f, bin := newFakeUnit(t, "active")
	if err := os.WriteFile(filepath.Join(f.dir, "result"), []byte("success\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := run(t, bin, 600*time.Millisecond, false, func() {
		for i := 1; i <= 10; i++ {
			_ = os.WriteFile(filepath.Join(f.dir, "nrestarts"), []byte(strconv.Itoa(i)+"\n"), 0o644)
			time.Sleep(20 * time.Millisecond)
		}
	})
	if !st.Broken || !strings.Contains(st.BrokenReason, "restarting often") {
		t.Fatalf("frequent restarts after success not reported: %+v", st)
	}
	if st.Restarts != 10 {
		t.Fatalf("restarts = %d, want 10", st.Restarts)
	}
}

func TestRestartLimitIsSetPerUnitAndDefaultsToTen(t *testing.T) {
	// A supervisor sets its own limit: three restarts of any result are enough to mark this unit.
	f, bin := newFakeUnit(t, "active")
	if err := os.WriteFile(filepath.Join(f.dir, "result"), []byte("success\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unit, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond, RestartLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	go func() {
		time.Sleep(100 * time.Millisecond)
		for i := 1; i <= 3; i++ {
			_ = os.WriteFile(filepath.Join(f.dir, "nrestarts"), []byte(strconv.Itoa(i)+"\n"), 0o644)
			time.Sleep(20 * time.Millisecond)
		}
	}()
	unit.Run(ctx)
	if st := unit.Status(); !st.Broken || !strings.Contains(st.BrokenReason, "restarting often: 3") {
		t.Fatalf("limit 3 not applied: %+v", st)
	}

	def, err := NewUnit(UnitSpec{Name: "worker.service"})
	if err != nil {
		t.Fatal(err)
	}
	if def.restartLimit != DefaultRestartLimit || DefaultRestartLimit != 10 {
		t.Fatalf("default limit = %d, want 10", def.restartLimit)
	}
}

func TestUnreadableUnitReportsNoCurrentRestartCount(t *testing.T) {
	_, bin := newFakeUnit(t, "err")
	st := run(t, bin, 150*time.Millisecond, false, nil)
	if st.Readable {
		t.Fatalf("unreadable unit marked readable: %+v", st)
	}
	_, bin = newFakeUnit(t, "active")
	if ok := run(t, bin, 100*time.Millisecond, false, nil); !ok.Readable {
		t.Fatalf("readable unit marked unreadable: %+v", ok)
	}
}
