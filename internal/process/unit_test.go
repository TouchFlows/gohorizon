package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSystemctl stands in for systemctl. The state file holds one word: active, inactive, failed or
// missing. show reports it, start records a start and makes the unit active, stop records a stop and
// makes it inactive. Every start and stop is appended to the log.
func fakeSystemctl(t *testing.T, initial string) (bin, state, log string) {
	t.Helper()
	dir := t.TempDir()
	state = filepath.Join(dir, "state")
	log = filepath.Join(dir, "log")
	bin = filepath.Join(dir, "systemctl")
	if err := os.WriteFile(state, []byte(initial+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
s=$(cat "` + state + `")
case "$1" in
  show)
    case "$s" in
      active) printf 'LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\n' ;;
      failed) printf 'LoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\n' ;;
      missing) printf 'LoadState=not-found\nActiveState=inactive\nSubState=dead\nResult=success\n' ;;
      *) printf 'LoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\n' ;;
    esac ;;
  start) echo start >> "` + log + `"; echo active > "` + state + `" ;;
  stop) echo stop >> "` + log + `"; echo inactive > "` + state + `" ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, state, log
}

// watch runs a unit for d, calling between at its midpoint, and returns its final status.
func watch(t *testing.T, spec UnitSpec, d time.Duration, between func()) UnitStatus {
	t.Helper()
	unit, err := NewUnit(spec)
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

func logOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func setState(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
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

func TestUnitAdoptsRunningUnitWithoutRestart(t *testing.T) {
	bin, _, log := fakeSystemctl(t, "active")
	st := watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond, nil)

	if got := logOf(t, log); got != "" {
		t.Fatalf("adopted unit was started or stopped:\n%s", got)
	}
	if st.ActiveState != "active" || st.Starts != 0 {
		t.Fatalf("status = %+v, want active with no GoHorizon starts", st)
	}
}

func TestUnitStartsOnceWhenInactiveAndLeavesItRunning(t *testing.T) {
	bin, _, log := fakeSystemctl(t, "inactive")
	st := watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond, nil)

	if got := strings.Count(logOf(t, log), "start"); got != 1 {
		t.Fatalf("starts = %d, want exactly 1", got)
	}
	if st.Starts != 1 || st.ActiveState != "active" {
		t.Fatalf("status = %+v", st)
	}
	if strings.Contains(logOf(t, log), "stop") {
		t.Fatal("unit stopped at exit without systemd_stop_on_exit")
	}
}

func TestUnitRespectsAnOperatorStop(t *testing.T) {
	bin, state, log := fakeSystemctl(t, "inactive")
	st := watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 300*time.Millisecond,
		func() { setState(t, state, "inactive") })

	if got := strings.Count(logOf(t, log), "start"); got != 1 {
		t.Fatalf("GoHorizon started the unit again after an operator stop: %d starts", got)
	}
	if st.ActiveState != "inactive" || !strings.Contains(st.Note, "stopped outside GoHorizon") {
		t.Fatalf("operator stop not reported: %+v", st)
	}
}

func TestUnitNeverStartsAFailedUnit(t *testing.T) {
	bin, _, log := fakeSystemctl(t, "failed")
	st := watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond, nil)

	if logOf(t, log) != "" {
		t.Fatalf("failed unit was started by GoHorizon:\n%s", logOf(t, log))
	}
	if st.ActiveState != "failed" || !strings.Contains(st.Note, "left to systemd") {
		t.Fatalf("failure not reported: %+v", st)
	}
}

func TestUnitReportsAMissingUnitAndDoesNotStartIt(t *testing.T) {
	bin, _, log := fakeSystemctl(t, "missing")
	st := watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond, nil)

	if logOf(t, log) != "" {
		t.Fatal("missing unit was started")
	}
	if !strings.Contains(st.Note, "not installed") {
		t.Fatalf("missing unit not reported: %+v", st)
	}
}

func TestUnitStopsAtExitOnlyWhenConfigured(t *testing.T) {
	bin, state, _ := fakeSystemctl(t, "active")
	watch(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond, StopOnExit: true}, 100*time.Millisecond, nil)
	if data, _ := os.ReadFile(state); strings.TrimSpace(string(data)) != "inactive" {
		t.Fatalf("unit still active after StopOnExit: %q", data)
	}
}
