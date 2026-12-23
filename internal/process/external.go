package process

import (
	"context"
	"errors"
	"fmt"
	"github.com/gohorizon/gohorizon/internal/spawn"
	"log/slog"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// External supervises one external command: it starts it, restarts it with backoff after an exit when
// it is asked to, and stops it with a configured signal followed by SIGKILL after a grace. It knows
// nothing about what the command does, so the core stays free of any workload's names. It shares the
// process-group handling of the queue:work manager, so an escalated kill reaches the command's children.
type External struct {
	spec ExternalSpec
	log  *slog.Logger
}

// ExternalSpec is one external command as the supervisor was configured with it. Env is the already
// resolved KEY=VALUE list: the command gets exactly these variables and nothing inherited.
type ExternalSpec struct {
	Name       string
	Command    []string
	Dir        string
	Env        []string
	Restart    bool
	Backoff    time.Duration
	StopSignal syscall.Signal
	StopGrace  time.Duration
	Logger     *slog.Logger
}

// stopSignals maps the stop_signal names the configuration accepts to their values. KILL is deliberately
// absent: it is the escalation after the grace, never the first request.
var stopSignals = map[string]syscall.Signal{
	"SIGTERM": syscall.SIGTERM,
	"SIGINT":  syscall.SIGINT,
	"SIGQUIT": syscall.SIGQUIT,
	"SIGHUP":  syscall.SIGHUP,
}

// StopSignal returns the signal a configured stop_signal name stands for. ok is false for a name the
// configuration does not accept.
func StopSignal(name string) (sig syscall.Signal, ok bool) {
	sig, ok = stopSignals[name]
	return sig, ok
}

// NewExternal checks the spec and returns the supervisor for one command. A spec that could not start a
// command is refused here, so the service never reaches a state where a configured process cannot run.
func NewExternal(spec ExternalSpec) (*External, error) {
	if spec.Name == "" {
		return nil, errors.New("external process: name is required")
	}
	if len(spec.Command) == 0 || spec.Command[0] == "" {
		return nil, fmt.Errorf("external process %q: command is required", spec.Name)
	}
	if !filepath.IsAbs(spec.Command[0]) {
		return nil, fmt.Errorf("external process %q: command %q must be an absolute path; no shell is used", spec.Name, spec.Command[0])
	}
	if spec.Dir == "" {
		return nil, fmt.Errorf("external process %q: working directory is required", spec.Name)
	}
	if spec.Backoff <= 0 {
		return nil, fmt.Errorf("external process %q: backoff must be positive", spec.Name)
	}
	if spec.StopGrace <= 0 {
		return nil, fmt.Errorf("external process %q: stop grace must be positive", spec.Name)
	}
	if spec.StopSignal == 0 {
		spec.StopSignal = syscall.SIGTERM
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	return &External{spec: spec, log: spec.Logger}, nil
}

// ResolveEnv turns an allow-list of variable names into the KEY=VALUE list a command gets. A name the
// service's environment does not hold is returned in missing, so the caller can say so by name; its value
// is never logged.
func ResolveEnv(names []string, lookup func(string) (string, bool)) (env []string, missing []string) {
	env = make([]string, 0, len(names))
	for _, name := range names {
		value, ok := lookup(name)
		if !ok {
			missing = append(missing, name)
			continue
		}
		env = append(env, name+"="+value)
	}
	return env, missing
}

// Run keeps the command running until ctx ends. When ctx ends the command gets its stop signal, then
// SIGKILL once the grace has passed, and Run returns only after the command has been reaped. An exit that
// was not asked for restarts the command after a backoff when Restart is set, and otherwise leaves it down.
func (e *External) Run(ctx context.Context) {
	streak := 0
	for {
		started := time.Now()
		stopped, err := e.runOnce(ctx)
		if stopped || ctx.Err() != nil {
			e.log.Info("external process stopped", "process", e.spec.Name)
			return
		}
		code, reason := exitStatus(err)
		if !e.spec.Restart {
			e.log.Warn("external process exited and restart is never; it stays down",
				"process", e.spec.Name, "exit_code", code, "reason", reason)
			return
		}
		// A run that lasted a while was healthy, so its exit starts the backoff over.
		if time.Since(started) >= e.stableWindow() {
			streak = 0
		}
		streak++
		delay := e.backoffFor(streak)
		e.log.Warn("external process exited, restarting",
			"process", e.spec.Name, "exit_code", code, "reason", reason,
			"restarts", streak, "next_start_in", delay.String())
		if !sleepUnlessDone(ctx, delay) {
			e.log.Info("external process stopped", "process", e.spec.Name)
			return
		}
	}
}

// runOnce starts the command and returns when it exits. stopped is true when the exit followed a stop
// request, and err is then whatever Wait reported. A start failure comes back as stopped false with its error.
func (e *External) runOnce(ctx context.Context) (stopped bool, err error) {
	cmd := exec.Command(e.spec.Command[0], e.spec.Command[1:]...)
	cmd.Dir = e.spec.Dir
	// A non-nil slice: a nil Env would make the command inherit the service's whole environment.
	cmd.Env = append(make([]string, 0, len(e.spec.Env)), e.spec.Env...)
	setProcessGroup(cmd)
	if err := spawn.Start(cmd); err != nil {
		return false, err
	}
	pid := cmd.Process.Pid
	e.log.Info("external process started", "process", e.spec.Name, "pid", pid)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return false, err
	case <-ctx.Done():
	}

	e.log.Info("stopping external process", "process", e.spec.Name, "pid", pid,
		"signal", e.spec.StopSignal.String(), "grace", e.spec.StopGrace.String())
	if err := signalGroup(pid, e.spec.StopSignal); err != nil {
		e.log.Warn("stop signal failed", "process", e.spec.Name, "pid", pid, "error", err)
	}
	grace := time.NewTimer(e.spec.StopGrace)
	defer grace.Stop()
	select {
	case err := <-done:
		return true, err
	case <-grace.C:
		e.log.Warn("external process did not stop within the grace, escalating to SIGKILL",
			"process", e.spec.Name, "pid", pid, "grace", e.spec.StopGrace.String())
		if err := signalKillGroup(pid); err != nil {
			e.log.Error("SIGKILL escalation failed", "process", e.spec.Name, "pid", pid, "error", err)
		}
		return true, <-done
	}
}

// stableWindow is how long a run must last to count as healthy. It matches the queue:work manager's rule
// so the two supervisors read a stable run the same way.
func (e *External) stableWindow() time.Duration {
	return 2*e.spec.Backoff + 30*time.Second
}

// backoffFor doubles the first delay for each consecutive quick failure, up to the larger of a minute and
// the configured backoff.
func (e *External) backoffFor(streak int) time.Duration {
	limit := time.Minute
	if e.spec.Backoff > limit {
		limit = e.spec.Backoff
	}
	d := e.spec.Backoff
	for i := 1; i < streak; i++ {
		d *= 2
		if d >= limit {
			return limit
		}
	}
	return d
}

// sleepUnlessDone waits for d and reports false if ctx ended first.
func sleepUnlessDone(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
