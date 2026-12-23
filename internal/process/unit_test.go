package process

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSystemctl is a stand-in for systemctl: is-active succeeds while the state file exists, start
// creates it, stop removes it, and every start or stop is appended to the log.
func fakeSystemctl(t *testing.T) (bin, state, log string) {
	t.Helper()
	dir := t.TempDir()
	state = filepath.Join(dir, "state")
	log = filepath.Join(dir, "log")
	bin = filepath.Join(dir, "systemctl")
	script := `#!/bin/sh
case "$1" in
  is-active) [ -f "` + state + `" ] && exit 0; exit 3 ;;
  start) echo start >> "` + log + `"; touch "` + state + `" ;;
  stop) echo stop >> "` + log + `"; rm -f "` + state + `" ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, state, log
}

func runUnitFor(t *testing.T, spec UnitSpec, d time.Duration) {
	t.Helper()
	unit, err := NewUnit(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	done := make(chan struct{})
	go func() { unit.Run(ctx); close(done) }()
	<-done
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func TestNewUnitRefusesWhatIsNotOnePlainService(t *testing.T) {
	for _, name := range []string{"", "worker", "worker.timer", "worker@.service", "../x.service", "a b.service"} {
		if _, err := NewUnit(UnitSpec{Name: name}); err == nil {
			t.Errorf("NewUnit(%q) accepted", name)
		}
	}
	if _, err := NewUnit(UnitSpec{Name: "worker.service", Systemctl: "systemctl"}); err == nil {
		t.Error("relative systemctl path accepted")
	}
}

func TestUnitAdoptsRunningUnitWithoutRestart(t *testing.T) {
	bin, state, log := fakeSystemctl(t)
	if err := os.WriteFile(state, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	runUnitFor(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond)

	if got := readLog(t, log); strings.Contains(got, "start") || strings.Contains(got, "stop") {
		t.Fatalf("adopted unit was started or stopped:\n%s", got)
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatal("unit left running at exit was stopped anyway")
	}
}

func TestUnitStartsWhenAbsentAndLeavesItRunningByDefault(t *testing.T) {
	bin, state, log := fakeSystemctl(t)
	runUnitFor(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond}, 150*time.Millisecond)

	if got := readLog(t, log); !strings.Contains(got, "start") {
		t.Fatalf("absent unit not started; log:\n%s", got)
	}
	if strings.Contains(readLog(t, log), "stop") {
		t.Fatal("unit stopped at exit without systemd_stop_on_exit")
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatal("unit not running after GoHorizon exit")
	}
}

func TestUnitStopsAtExitWhenConfigured(t *testing.T) {
	bin, state, log := fakeSystemctl(t)
	runUnitFor(t, UnitSpec{Name: "worker.service", Systemctl: bin, Poll: 20 * time.Millisecond, StopOnExit: true}, 150*time.Millisecond)

	if !strings.Contains(readLog(t, log), "stop") {
		t.Fatal("unit not stopped at exit with StopOnExit")
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("unit still running after StopOnExit")
	}
}
