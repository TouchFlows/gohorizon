package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// DefaultSystemctl is where a systemd host keeps the systemctl this package runs.
const DefaultSystemctl = "/usr/bin/systemctl"

// unitNameRE accepts a plain service unit name. Templates (name@.service) and anything with a
// path or a space are refused, so a configured name always means one unit.
var unitNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}\.service$`)

// Unit runs one systemd service that GoHorizon starts, stops and watches. It is the other
// route for a supervisor's workers: the unit file names the account the worker runs as, so
// GoHorizon itself needs no capabilities to switch users. It needs a polkit rule that lets its
// own account manage this one unit. A rule that grants only that unit is enough, for example a
// polkit rule that answers yes to org.freedesktop.systemd1.manage-units when the subject is the
// GoHorizon account and the unit property is this unit's name.
type Unit struct {
	name         string
	binary       string
	poll         time.Duration
	restartDelay time.Duration
	stopTimeout  time.Duration
	stopOnExit   bool
	log          *slog.Logger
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
	// running (adopted) keeps running across a GoHorizon restart.
	StopOnExit bool
	Logger     *slog.Logger
}

// NewUnit checks the spec. The unit name is the only argument that comes from configuration, and
// it is passed as one argv element with no shell.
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
		spec.StopTimeout = 2 * time.Minute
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
	}, nil
}

// Name is the unit's name, for logs and health.
func (u *Unit) Name() string { return u.name }

// systemctl runs one verb against the unit with a fixed, minimal environment, so systemctl never
// sees the service's secrets.
func (u *Unit) runVerb(ctx context.Context, verb string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, u.binary, verb, u.name)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// Active reports whether the unit is running. Exit 3 from is-active means "inactive", which is a
// normal answer; any other failure is an error.
func (u *Unit) Active(ctx context.Context) (bool, error) {
	cmd := exec.CommandContext(ctx, u.binary, "is-active", "--quiet", u.name)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
		return false, nil
	}
	return false, fmt.Errorf("systemctl is-active %s: %w", u.name, err)
}

// Start asks systemd to start the unit and waits for the start job to finish.
func (u *Unit) Start(ctx context.Context) error {
	out, err := u.runVerb(ctx, "start")
	if err != nil {
		return fmt.Errorf("systemctl start %s: %w: %s", u.name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Stop asks systemd to stop the unit and waits for it to finish.
func (u *Unit) Stop(ctx context.Context) error {
	out, err := u.runVerb(ctx, "stop")
	if err != nil {
		return fmt.Errorf("systemctl stop %s: %w: %s", u.name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Run keeps the unit up until ctx ends: it starts the unit when it is not running, checks it on
// every poll, and restarts it after a failed start once the restart delay has passed. A unit that is
// already running is adopted as it is, without a restart. When ctx ends the unit is stopped only if
// StopOnExit is set; otherwise it keeps running.
func (u *Unit) Run(ctx context.Context) {
	u.log.Info("systemd unit under supervision", "unit", u.name)
	wasActive := false
	for ctx.Err() == nil {
		checkCtx, cancel := context.WithTimeout(ctx, u.poll)
		active, err := u.Active(checkCtx)
		cancel()
		switch {
		case err != nil:
			u.log.Warn("cannot read systemd unit state", "unit", u.name, "error", err)
		case active && !wasActive:
			u.log.Info("systemd unit is running", "unit", u.name)
		case !active:
			if wasActive {
				u.log.Warn("systemd unit stopped unexpectedly, starting it again", "unit", u.name)
			}
			startCtx, cancelStart := context.WithTimeout(ctx, u.stopTimeout)
			err := u.Start(startCtx)
			cancelStart()
			if err != nil {
				u.log.Warn("systemd unit did not start", "unit", u.name, "error", err, "retry_in", u.restartDelay.String())
				if !sleepUnlessDone(ctx, u.restartDelay) {
					break
				}
				continue
			}
			u.log.Info("systemd unit started", "unit", u.name)
		}
		wasActive = active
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
