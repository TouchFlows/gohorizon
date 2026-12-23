package process

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gohorizon/gohorizon/internal/spawn"
)

// DefaultSystemctl is where a systemd host keeps the systemctl this package runs.
const DefaultSystemctl = "/usr/bin/systemctl"

// unitNameRE accepts a plain service unit name. Templates and instances (name@.service,
// name@1.service), paths and spaces are refused, so a configured name always means one unit.
var unitNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}\.service$`)

const (
	// readTimeout bounds one `systemctl show`. Reads run on their own timer, not the watch context, so
	// a shutdown does not cancel a read halfway and record it as a failure.
	readTimeout = 10 * time.Second
	// startTimeout bounds the one start GoHorizon makes. systemd's own job timeout normally ends a
	// start first.
	startTimeout = time.Minute
	// stopTimeout bounds the stop at shutdown. It stays under the unit's TimeoutStopSec=180s, so
	// systemd's own stop timeout is never the longer of the two.
	stopTimeout = 170 * time.Second
	// crashWindow and crashLimit define a crash loop: this many automatic restarts (systemd's
	// NRestarts counter) within the window.
	crashWindow = 10 * time.Minute
	crashLimit  = 3
	// DefaultRestartLimit is how many automatic restarts of any result, within crashWindow, make a unit
	// broken ("restarting often") when the supervisor does not set systemd_restart_limit. systemd reports
	// success when it restarts a unit, so a worker that fails every few seconds can show no failure at a
	// reading; this count still sees the restarts themselves.
	DefaultRestartLimit = 10
)

// Unit watches one systemd service that GoHorizon adopts. The unit file names the account the
// worker runs as, so GoHorizon needs no user-switching rights on this route. The policy:
//
//   - The first successful reading uses up GoHorizon's start decision, whatever the state. Only a
//     loaded unit that is inactive at that reading is started, and only that once.
//   - After that GoHorizon never starts the unit. A unit an operator stops stays stopped, and the
//     stop is reported as such only if the unit was seen active first.
//   - A failed unit is never started by GoHorizon: systemd's restart policy owns failures.
//   - A broken unit (failed, not installed, masked, bad setting, start refused, unreadable, or in a
//     crash loop) is reported as broken; the overall health status becomes degraded.
type Unit struct {
	name         string
	binary       string
	poll         time.Duration
	stopOnExit   bool
	restartLimit int
	log          *slog.Logger
	readTimeout  time.Duration
	startTimeout time.Duration
	stopTimeout  time.Duration
	now          func() time.Time

	mu     sync.Mutex
	status UnitStatus
	// decided is true once the first successful reading used up the start decision.
	decided bool
	// seenActive is true once the unit has been seen active by this process.
	seenActive bool
	// startErr is the error of GoHorizon's start, kept until the unit is seen active.
	startErr string
	// readErr is the error of the most recent reading, empty when the last reading succeeded.
	readErr      string
	baselined    bool
	lastRestarts int
	restartTimes []time.Time
	// allRestartTimes holds every automatic restart in the window, whatever the Result was.
	allRestartTimes []time.Time
}

// UnitStatus is what GoHorizon last observed about the unit, for health and logs.
type UnitStatus struct {
	Name        string
	LoadState   string
	ActiveState string
	SubState    string
	Result      string
	// Starts counts the starts GoHorizon itself made. It never counts a start systemd made.
	Starts int
	// Restarts is systemd's own automatic-restart counter for the unit, as of the last successful
	// reading. It is stale while Readable is false.
	Restarts int
	// Readable is false when the last reading failed, so Restarts is not current.
	Readable bool
	// Note says what GoHorizon is doing about the unit now, in words an operator can read.
	Note string
	// LastError is the most recent failure reading or starting the unit, including a polkit refusal.
	LastError string
	// Broken is true when the unit needs an operator: see the policy on Unit.
	Broken bool
	// BrokenReason says why the unit is broken; empty when it is not.
	BrokenReason string
	// ObservedAt is when the last reading was taken, unix seconds; 0 before the first one.
	ObservedAt int64
}

// UnitSpec is one configured unit. Zero durations take defaults; Systemctl defaults to
// DefaultSystemctl.
type UnitSpec struct {
	Name      string
	Systemctl string
	Poll      time.Duration
	// StopOnExit stops the unit when GoHorizon shuts down. Off by default: a unit that was already
	// running keeps running across a GoHorizon restart.
	StopOnExit bool
	// RestartLimit is how many automatic restarts of any result, within ten minutes, make the unit
	// broken. Zero takes DefaultRestartLimit.
	RestartLimit int
	Logger       *slog.Logger
}

// NewUnit checks the spec. The unit name is the only argument that comes from configuration; it is
// passed as one argv element with no shell.
func NewUnit(spec UnitSpec) (*Unit, error) {
	if !unitNameRE.MatchString(spec.Name) {
		return nil, fmt.Errorf("systemd unit %q must be a plain service name such as worker.service", spec.Name)
	}
	if spec.Systemctl == "" {
		spec.Systemctl = DefaultSystemctl
	}
	if !strings.HasPrefix(spec.Systemctl, "/") {
		return nil, fmt.Errorf("systemd unit %q: systemctl path %q must be absolute", spec.Name, spec.Systemctl)
	}
	if spec.Poll <= 0 {
		spec.Poll = 10 * time.Second
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	if spec.RestartLimit <= 0 {
		spec.RestartLimit = DefaultRestartLimit
	}
	return &Unit{
		name:         spec.Name,
		binary:       spec.Systemctl,
		poll:         spec.Poll,
		stopOnExit:   spec.StopOnExit,
		restartLimit: spec.RestartLimit,
		log:          spec.Logger,
		readTimeout:  readTimeout,
		startTimeout: startTimeout,
		stopTimeout:  stopTimeout,
		now:          time.Now,
		status:       UnitStatus{Name: spec.Name, Note: "waiting for the first reading"},
	}, nil
}

// Name is the unit's name, for logs and health.
func (u *Unit) Name() string { return u.name }

// Status returns the last observation. It is safe to call while Run is running.
func (u *Unit) Status() UnitStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status
}

// command builds a systemctl call with one argument per element, a fixed minimal environment and a
// bounded wait for the output pipes.
func (u *Unit) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, u.binary, append(args, u.name)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// reading is what one `systemctl show` said.
type reading struct {
	LoadState   string
	LoadError   string
	ActiveState string
	SubState    string
	Result      string
	Restarts    int
}

// show reads the unit's properties.
func (u *Unit) show(ctx context.Context) (reading, error) {
	var out, errOut bytes.Buffer
	cmd := u.command(ctx, "show", "--no-pager", "--no-ask-password",
		"--property=LoadState,LoadError,ActiveState,SubState,Result,NRestarts")
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := spawn.Run(cmd); err != nil {
		return reading{}, fmt.Errorf("systemctl show %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	var r reading
	scanner := bufio.NewScanner(&out)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "LoadState":
			r.LoadState = value
		case "LoadError":
			r.LoadError = value
		case "ActiveState":
			r.ActiveState = value
		case "SubState":
			r.SubState = value
		case "Result":
			r.Result = value
		case "NRestarts":
			if n, err := strconv.Atoi(value); err == nil {
				r.Restarts = n
			}
		}
	}
	if r.ActiveState == "" || r.LoadState == "" {
		return reading{}, fmt.Errorf("systemctl show %s: the reply has no LoadState or ActiveState", u.name)
	}
	return r, nil
}

// Start asks systemd to start the unit and waits for the start job to finish.
func (u *Unit) Start(ctx context.Context) error {
	var errOut bytes.Buffer
	cmd := u.command(ctx, "start", "--no-ask-password")
	cmd.Stderr = &errOut
	if err := spawn.Run(cmd); err != nil {
		return fmt.Errorf("systemctl start %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// Stop asks systemd to stop the unit and waits for it to finish.
func (u *Unit) Stop(ctx context.Context) error {
	var errOut bytes.Buffer
	cmd := u.command(ctx, "stop", "--no-ask-password")
	cmd.Stderr = &errOut
	if err := spawn.Run(cmd); err != nil {
		return fmt.Errorf("systemctl stop %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// Run watches the unit until ctx ends. When ctx ends it stops the unit only if StopOnExit is set.
func (u *Unit) Run(ctx context.Context) {
	u.log.Info("systemd unit under supervision", "unit", u.name)
	for ctx.Err() == nil {
		u.observe(ctx)
		if !sleepUnlessDone(ctx, u.poll) {
			break
		}
	}
	if !u.stopOnExit {
		u.log.Info("GoHorizon is stopping; systemd unit left running", "unit", u.name)
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), u.stopTimeout)
	defer cancel()
	if err := u.Stop(stopCtx); err != nil {
		u.log.Error("stopping systemd unit at shutdown failed", "unit", u.name, "error", err)
		return
	}
	u.log.Info("systemd unit stopped", "unit", u.name)
}

// observe takes one reading, applies the policy and records the result. The start GoHorizon may make
// runs without u.mu held, so Status (and so health and metrics) is never blocked behind systemd.
func (u *Unit) observe(ctx context.Context) {
	readCtx, cancel := context.WithTimeout(context.Background(), u.readTimeout)
	r, err := u.show(readCtx)
	cancel()
	now := u.now()

	u.mu.Lock()
	if err != nil {
		// A read that failed because GoHorizon is shutting down says nothing about the unit.
		if ctx.Err() == nil {
			u.status.Readable = false
			u.readErr = err.Error()
			u.status.LastError = err.Error()
			u.status.ObservedAt = now.Unix()
			u.status.Note = "cannot read the unit state; will try again"
			u.setBroken(u.readErr)
			u.log.Warn("cannot read systemd unit state", "unit", u.name, "error", err)
		}
		u.mu.Unlock()
		return
	}
	u.readErr = ""
	u.status.Readable = true
	u.status.LoadState, u.status.ActiveState, u.status.SubState, u.status.Result = r.LoadState, r.ActiveState, r.SubState, r.Result
	u.status.ObservedAt = now.Unix()
	if r.ActiveState == "active" || r.ActiveState == "activating" || r.ActiveState == "reloading" {
		u.seenActive = true
		u.startErr = ""
	}

	// The first successful reading uses up the start decision, whatever state the unit is in. A
	// shutdown that began before this reading never starts the unit.
	shouldStart := !u.decided && r.LoadState == "loaded" && r.ActiveState == "inactive" && ctx.Err() == nil
	u.decided = true
	u.trackRestarts(r.Restarts, r.Result, now)
	u.status.Restarts = r.Restarts
	if shouldStart {
		u.status.Note = "starting the unit at GoHorizon's startup"
	}
	u.mu.Unlock()

	started := false
	if shouldStart {
		started = u.startUnit()
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if started {
		u.status.Note = "started by GoHorizon at startup; state is checked at the next reading"
		u.status.LastError = ""
		u.status.Broken = false
		u.status.BrokenReason = ""
		return
	}
	u.classifyLocked(r)
}

// startUnit makes GoHorizon's one start of the unit. It takes u.mu only to record the result, never
// while systemd works. It reports whether the start succeeded.
func (u *Unit) startUnit() bool {
	ctx, cancel := context.WithTimeout(context.Background(), u.startTimeout)
	defer cancel()
	err := u.Start(ctx)

	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.startErr = err.Error()
		u.log.Warn("systemd unit did not start", "unit", u.name, "error", err)
		return false
	}
	u.status.Starts++
	u.startErr = ""
	u.log.Info("systemd unit started by GoHorizon at startup", "unit", u.name)
	return true
}

// classifyLocked sets the note and the broken state from the last reading. Callers hold u.mu.
func (u *Unit) classifyLocked(r reading) {
	var note string
	switch {
	case r.LoadState == "not-found":
		note = "unit is not installed on this host; GoHorizon will not start it"
	case r.LoadState == "masked":
		note = "unit is masked; GoHorizon will not start it"
	case r.LoadState == "bad-setting" || r.LoadState == "error":
		note = "unit has a load error; GoHorizon will not start it"
	case r.ActiveState == "failed":
		note = fmt.Sprintf("unit failed (%s); left to systemd's restart policy, not started by GoHorizon", r.Result)
	case r.ActiveState == "inactive" && u.seenActive:
		note = "unit was stopped outside GoHorizon; left stopped"
	case r.ActiveState == "inactive":
		note = "unit is inactive; GoHorizon will not start it again"
	default:
		note = "unit is " + r.ActiveState
	}
	u.status.Note = note
	u.status.LastError = u.startErr

	switch {
	case r.LoadState == "not-found" || r.LoadState == "masked" || r.LoadState == "bad-setting" || r.LoadState == "error":
		reason := r.LoadState
		if r.LoadError != "" {
			reason += ": " + r.LoadError
		}
		u.setBroken(reason)
	case r.ActiveState == "failed":
		u.setBroken("unit failed (result " + r.Result + ")")
	case u.startErr != "":
		u.setBroken("start failed: " + u.startErr)
	case u.crashLooping():
		u.setBroken(fmt.Sprintf("crash loop: %d automatic restarts after failures in %s", len(u.restartTimes), crashWindow))
	case u.restartingOften():
		u.setBroken(fmt.Sprintf("restarting often: %d automatic restarts in %s, whatever their result; often a crash with a non-zero exit code, sometimes a clean exit under Restart=always: check the exit code in the journal", len(u.allRestartTimes), crashWindow))
	default:
		u.status.Broken = false
		u.status.BrokenReason = ""
	}
}

// setBroken records that the unit needs an operator, with the reason.
func (u *Unit) setBroken(reason string) {
	u.status.Broken = true
	u.status.BrokenReason = reason
	u.status.LastError = reason
}

// trackRestarts counts systemd's automatic restarts that followed a failure. The first reading only
// sets the baseline: restarts from before GoHorizon adopted the unit are not a crash loop. A restart
// after a clean exit (Result "success", as a service with Restart=always produces) is not counted. A
// counter that goes down was reset, so the window starts again from it.
func (u *Unit) trackRestarts(total int, result string, now time.Time) {
	if !u.baselined {
		u.baselined = true
		u.lastRestarts = total
		return
	}
	if total < u.lastRestarts {
		u.lastRestarts = total
		u.restartTimes = nil
		u.allRestartTimes = nil
	}
	for i := u.lastRestarts; i < total; i++ {
		u.allRestartTimes = append(u.allRestartTimes, now)
		if result != "success" {
			u.restartTimes = append(u.restartTimes, now)
		}
	}
	u.lastRestarts = total
	cutoff := now.Add(-crashWindow)
	u.restartTimes = keepAfter(u.restartTimes, cutoff)
	u.allRestartTimes = keepAfter(u.allRestartTimes, cutoff)
}

// keepAfter returns the times after cutoff, reusing the slice's storage.
func keepAfter(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

// crashLooping reports whether the window holds at least crashLimit automatic restarts after failures.
func (u *Unit) crashLooping() bool {
	return len(u.restartTimes) >= crashLimit
}

// restartingOften reports whether the window holds at least the restart limit of automatic restarts,
// whatever their Result was.
func (u *Unit) restartingOften() bool {
	return len(u.allRestartTimes) >= u.restartLimit
}
