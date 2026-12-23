package process

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestExternalHelperProcess is the command the external supervisor tests run. It is launched through the
// real supervisor code (same process group, same environment rules) and behaves according to
// GOHORIZON_EXTERNAL_TEST_MODE. Each start appends a line to GOHORIZON_EXTERNAL_TEST_FILE, so a test can
// count how many times the command was started.
func TestExternalHelperProcess(t *testing.T) {
	mode := os.Getenv("GOHORIZON_EXTERNAL_TEST_MODE")
	if mode == "" {
		t.Skip("helper process only; launched by the external supervisor tests")
	}
	record := func(line string) {
		if path := os.Getenv("GOHORIZON_EXTERNAL_TEST_FILE"); path != "" {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.WriteString(line + "\n")
				_ = f.Close()
			}
		}
	}
	record("start")

	switch mode {
	case "run":
		// Exits cleanly on SIGTERM, the way a stream consumer finishes its batch and returns.
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		<-ch
		os.Exit(0)
	case "run-int":
		// Proves the configured stop signal is the one delivered: it records SIGINT and exits 0.
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT)
		<-ch
		record("interrupted")
		os.Exit(0)
	case "ignore-term":
		// Ignores the first stop so the grace must expire and SIGKILL must follow.
		signal.Ignore(syscall.SIGTERM)
		for {
			time.Sleep(time.Hour)
		}
	case "exit0":
		os.Exit(0)
	case "exit1":
		os.Exit(1)
	default:
		os.Exit(2)
	}
}

func externalSpec(t *testing.T, mode string) (ExternalSpec, string) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "starts.log")
	return ExternalSpec{
		Name:       "example-worker",
		Command:    []string{os.Args[0], "-test.run=TestExternalHelperProcess"},
		Dir:        t.TempDir(),
		Env:        []string{"GOHORIZON_EXTERNAL_TEST_MODE=" + mode, "GOHORIZON_EXTERNAL_TEST_FILE=" + record},
		Restart:    true,
		Backoff:    10 * time.Millisecond,
		StopSignal: syscall.SIGTERM,
		StopGrace:  10 * time.Second,
		Logger:     slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
	}, record
}

func countStarts(t *testing.T, path string) (int, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, ""
	}
	return strings.Count(string(raw), "start"), string(raw)
}

// runExternal starts the supervisor and returns a channel that closes when Run returns.
func runExternal(t *testing.T, spec ExternalSpec) (*External, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ext, err := NewExternal(spec)
	if err != nil {
		t.Fatalf("NewExternal: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ext.Run(ctx)
	}()
	t.Cleanup(cancel)
	return ext, cancel, done
}

func awaitCondition(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestExternalRestartsACrashedCommandWithBackoff(t *testing.T) {
	spec, record := externalSpec(t, "exit1")
	_, cancel, done := runExternal(t, spec)

	awaitCondition(t, 15*time.Second, "three starts", func() bool {
		n, _ := countStarts(t, record)
		return n >= 3
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the stop")
	}
}

func TestExternalWithRestartNeverStaysDown(t *testing.T) {
	spec, record := externalSpec(t, "exit0")
	spec.Restart = false
	_, _, done := runExternal(t, spec)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run kept restarting a command configured with restart never")
	}
	if n, _ := countStarts(t, record); n != 1 {
		t.Fatalf("starts = %d, want exactly one", n)
	}
}

func TestExternalStopSendsTheSignalAndWaitsForAClean(t *testing.T) {
	spec, record := externalSpec(t, "run")
	_, cancel, done := runExternal(t, spec)

	awaitCondition(t, 10*time.Second, "the command to start", func() bool {
		n, _ := countStarts(t, record)
		return n == 1
	})
	began := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the stop")
	}
	if elapsed := time.Since(began); elapsed >= spec.StopGrace {
		t.Fatalf("a command that exits on its stop signal took %s, which is the whole grace", elapsed)
	}
	if n, _ := countStarts(t, record); n != 1 {
		t.Fatalf("starts = %d; a stop must not restart the command", n)
	}
}

func TestExternalStopUsesTheConfiguredSignal(t *testing.T) {
	spec, record := externalSpec(t, "run-int")
	spec.StopSignal = syscall.SIGINT
	_, cancel, done := runExternal(t, spec)

	awaitCondition(t, 10*time.Second, "the command to start", func() bool {
		n, _ := countStarts(t, record)
		return n == 1
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the stop")
	}
	if _, raw := countStarts(t, record); !strings.Contains(raw, "interrupted") {
		t.Fatalf("command did not receive SIGINT; record = %q", raw)
	}
}

func TestExternalEscalatesToKillAfterTheGrace(t *testing.T) {
	spec, record := externalSpec(t, "ignore-term")
	spec.StopGrace = 300 * time.Millisecond
	_, cancel, done := runExternal(t, spec)

	awaitCondition(t, 10*time.Second, "the command to start", func() bool {
		n, _ := countStarts(t, record)
		return n == 1
	})
	began := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after SIGKILL")
	}
	elapsed := time.Since(began)
	if elapsed < spec.StopGrace {
		t.Fatalf("returned after %s, before the grace of %s had passed", elapsed, spec.StopGrace)
	}
	if n, _ := countStarts(t, record); n != 1 {
		t.Fatalf("starts = %d; a stop must not restart the command", n)
	}
}

func TestNewExternalRefusesASpecThatCannotRun(t *testing.T) {
	base := func() ExternalSpec {
		return ExternalSpec{
			Name:      "example-worker",
			Command:   []string{"/usr/bin/example", "consume"},
			Dir:       "example-dir",
			Backoff:   time.Second,
			StopGrace: time.Minute,
		}
	}
	cases := map[string]func(*ExternalSpec){
		"no name":          func(s *ExternalSpec) { s.Name = "" },
		"no command":       func(s *ExternalSpec) { s.Command = nil },
		"relative program": func(s *ExternalSpec) { s.Command = []string{"example"} },
		"no directory":     func(s *ExternalSpec) { s.Dir = "" },
		"zero backoff":     func(s *ExternalSpec) { s.Backoff = 0 },
		"zero grace":       func(s *ExternalSpec) { s.StopGrace = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			spec := base()
			mutate(&spec)
			if _, err := NewExternal(spec); err == nil {
				t.Fatal("NewExternal accepted a spec that cannot run")
			}
		})
	}
	if _, err := NewExternal(base()); err != nil {
		t.Fatalf("NewExternal refused a valid spec: %v", err)
	}
}

func TestExternalBackoffDoublesToTheLargerOfAMinuteOrBackoff(t *testing.T) {
	small, err := NewExternal(ExternalSpec{Name: "a", Command: []string{"/bin/a"}, Dir: "/", Backoff: time.Second, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute}
	for i, d := range want {
		if got := small.backoffFor(i + 1); got != d {
			t.Errorf("streak %d: backoff = %s, want %s", i+1, got, d)
		}
	}

	large, err := NewExternal(ExternalSpec{Name: "b", Command: []string{"/bin/b"}, Dir: "/", Backoff: 90 * time.Second, StopGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if got := large.backoffFor(5); got != 90*time.Second {
		t.Errorf("backoff above a minute = %s, want the configured 90s as the cap", got)
	}
}

func TestResolveEnvPassesOnlyTheAllowListedNames(t *testing.T) {
	service := map[string]string{"EXAMPLE_DB_DSN": "secret", "APP_ENV": "production", "UNRELATED": "x"}
	lookup := func(name string) (string, bool) {
		v, ok := service[name]
		return v, ok
	}
	env, missing := ResolveEnv([]string{"APP_ENV", "EXAMPLE_REDIS_URL", "EXAMPLE_DB_DSN"}, lookup)

	want := []string{"APP_ENV=production", "EXAMPLE_DB_DSN=secret"}
	if strings.Join(env, "|") != strings.Join(want, "|") {
		t.Fatalf("env = %v, want %v", env, want)
	}
	if len(missing) != 1 || missing[0] != "EXAMPLE_REDIS_URL" {
		t.Fatalf("missing = %v, want the one name the service does not hold", missing)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "UNRELATED=") {
			t.Fatal("a variable outside the allow-list reached the command")
		}
	}
}

func TestStopSignalAcceptsOnlyTheNamesTheConfigurationOffers(t *testing.T) {
	for _, name := range []string{"SIGTERM", "SIGINT", "SIGQUIT", "SIGHUP"} {
		if _, ok := StopSignal(name); !ok {
			t.Errorf("StopSignal(%q) refused a name the configuration accepts", name)
		}
	}
	if _, ok := StopSignal("SIGKILL"); ok {
		t.Error("StopSignal accepted SIGKILL, which is only the escalation")
	}
}
