//go:build linux

// Package spawn is the one way GoHorizon starts a child process. Every child it starts passes through
// Start, which clears the calling thread's ambient capability set first, so a child never inherits
// capabilities the supervisor holds for its own use (CAP_SETUID, CAP_SETGID, CAP_KILL for run_as).
//
// Capability sets belong to an OS thread, not to the process. Clearing the set on one thread does not
// change the others, and Go may fork from any of them, so the clear has to run on the thread that does
// the fork, every time. The thread is locked for the duration of the start.
package spawn

import (
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
)

const (
	prCapAmbient         = 47 // PR_CAP_AMBIENT
	prCapAmbientClearAll = 4  // PR_CAP_AMBIENT_CLEAR_ALL
)

// Start starts cmd on a thread whose ambient capability set has been cleared. If the clear fails, the
// command is not started.
func Start(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("spawn: clearing the ambient capability set before start: %w", errno)
	}
	return cmd.Start()
}

// Run starts cmd with Start and waits for it, as exec.Cmd.Run does.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	return cmd.Wait()
}
