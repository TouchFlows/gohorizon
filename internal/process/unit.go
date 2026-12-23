package process

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DefaultSystemctl is where a systemd host keeps the systemctl this package runs.
const DefaultSystemctl = "/usr/bin/systemctl"

// unitNameRE accepts a plain service unit name. Templates and instances (name@.service,
// name@1.service), paths and spaces are refused, so a configured name always means one unit.
var unitNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}\.service$`)

// Unit watches one systemd service that GoHorizon adopts. The unit file names the account the
// worker runs as, so GoHorizon needs no user-switching rights on this route. Policy:
//   - a unit that is running (or activating, deactivating, reloading, auto-restarting) is left alone;
//   - a unit that is not loaded is reported, not retried until it loads;
//   - the first time a loaded unit is found inactive, GoHorizon starts it once;
//   - a unit an operator stopped stays stopped, and the stop is reported;
//   - a failed unit is never started by GoHorizon: systemd's own restart policy owns that, and the
//     failure is reported.
type Unit struct {
	name         string
	binary       string
	poll         time.Duration
	restartDelay time.Duration
	stopTimeout  time.Duration
	stopOnExit   bool
	log          *slog.Logger

	mu     sync.Mutex
	status UnitStatus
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
	// Note says what GoHorizon is doing about the unit now, in words an operator can read.
	Note string
	// LastError is the most recent failure reading or starting the unit, including a polkit refusal.
	LastError string
	// ObservedAt is when the last reading was taken, unix seconds; 0 before the first one.
	ObservedAt int64
}

// UnitSpec is one configured unit. Zero durations take defaults; Systemctl defaults to
// DefaultSystemctl.
type UnitSpec struct {
	Name         string
	Systemctl    string
	Poll         time.Duration
	RestartDelay time.Duration
	StopTimeout  time.Duration
	// StopOnExit stops the unit when GoHorizon shuts down. Off by default: a unit that was already
	// running keeps running across a GoHorizon restart.
	StopOnExit bool
	Logger     *slog.Logger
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
	if spec.RestartDelay <= 0 {
		spec.RestartDelay = 5 * time.Second
	}
	if spec.StopTimeout <= 0 {
		spec.StopTimeout = 5 * time.Minute
	}
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	return &Unit{
		name:         spec.Name,
		binary:       spec.Systemctl,
		poll:         spec.Poll,
		restartDelay: spec.RestartDelay,
		stopTimeout:  spec.StopTimeout,
		stopOnExit:   spec.StopOnExit,
		log:          spec.Logger,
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

func (u *Unit) update(change func(*UnitStatus)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	change(&u.status)
}

// command builds a systemctl call with one argument per element, a fixed minimal environment, and a
// bounded wait for output pipes, so a stuck child cannot hold the call past its context.
func (u *Unit) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, u.binary, append(args, u.name)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// show reads the unit's load, active and sub states and its last result.
func (u *Unit) show(ctx context.Context) (UnitStatus, error) {
	var out bytes.Buffer
	cmd := u.command(ctx, "show", "--no-pager", "--no-ask-password",
		"--property=LoadState,ActiveState,SubState,Result")
	cmd.Stdout = &out
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return UnitStatus{}, fmt.Errorf("systemctl show %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	var st UnitStatus
	scanner := bufio.NewScanner(&out)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "LoadState":
			st.LoadState = value
		case "ActiveState":
			st.ActiveState = value
		case "SubState":
			st.SubState = value
		case "Result":
			st.Result = value
		}
	}
	if st.ActiveState == "" {
		return UnitStatus{}, fmt.Errorf("systemctl show %s: no ActiveState in the reply", u.name)
	}
	return st, nil
}

// Start asks systemd to start the unit and waits for the start job to finish.
func (u *Unit) Start(ctx context.Context) error {
	var errOut bytes.Buffer
	cmd := u.command(ctx, "start", "--no-ask-password")
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl start %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// Stop asks systemd to stop the unit and waits for it to finish.
func (u *Unit) Stop(ctx context.Context) error {
	var errOut bytes.Buffer
	cmd := u.command(ctx, "stop", "--no-ask-password")
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl stop %s: %w: %s", u.name, err, strings.TrimSpace(errOut.String()))
	}
	return nil
}

// Run watches the unit until ctx ends. When ctx ends it stops the unit only if StopOnExit is set.
func (u *Unit) Run(ctx context.Context) {
	u.log.Info("systemd unit under supervision", "unit", u.name)
	startAttempted := false
	lastActive := ""
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, u.poll)
		st, err := u.show(readCtx)
		cancel()
		now := time.Now().Unix()
		if err != nil {
			u.update(func(s *UnitStatus) {
				s.LastError = err.Error()
				s.ObservedAt = now
				s.Note = "cannot read the unit state; will try again"
			})
			u.log.Warn("cannot read systemd unit state", "unit", u.name, "error", err)
			if !sleepUnlessDone(ctx, u.poll) {
				break
			}
			continue
		}

		var note string
		startNow := false
		switch {
		case st.LoadState == "not-found":
			note = "unit is not installed on this host; waiting for it to load"
		case st.ActiveState == "failed":
			note = fmt.Sprintf("unit failed (%s); left to systemd's restart policy, not started by GoHorizon", st.Result)
		case st.ActiveState == "inactive" && !startAttempted:
			note = "unit is inactive; starting it once"
			startNow = true
		case st.ActiveState == "inactive":
			note = "unit was stopped outside GoHorizon; left stopped"
		default:
			note = "unit is " + st.ActiveState
		}

		if startNow {
			startAttempted = true
			startCtx, cancelStart := context.WithTimeout(ctx, u.stopTimeout)
			err := u.Start(startCtx)
			cancelStart()
			u.update(func(s *UnitStatus) {
				s.LoadState, s.ActiveState, s.SubState, s.Result = st.LoadState, st.ActiveState, st.SubState, st.Result
				s.ObservedAt = now
				if err != nil {
					s.LastError = err.Error()
					s.Note = "start failed; left to the next reading and systemd's policy"
				} else {
					s.LastError = ""
					s.Starts++
					s.Note = "started by GoHorizon at startup"
				}
			})
			if err != nil {
				u.log.Warn("systemd unit did not start", "unit", u.name, "error", err)
			} else {
				u.log.Info("systemd unit started", "unit", u.name)
			}
		} else {
			u.update(func(s *UnitStatus) {
				s.LoadState, s.ActiveState, s.SubState, s.Result = st.LoadState, st.ActiveState, st.SubState, st.Result
				s.ObservedAt = now
				s.LastError = ""
				s.Note = note
			})
			if st.ActiveState != lastActive {
				u.log.Info("systemd unit state", "unit", u.name, "load", st.LoadState,
					"active", st.ActiveState, "sub", st.SubState, "result", st.Result, "note", note)
			}
		}
		lastActive = st.ActiveState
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
