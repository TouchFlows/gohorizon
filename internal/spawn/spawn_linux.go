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
	"unsafe"
)

const (
	prCapAmbient         = 47 // PR_CAP_AMBIENT
	prCapAmbientClearAll = 4  // PR_CAP_AMBIENT_CLEAR_ALL

	linuxCapabilityVersion3 = 0x20080522
)

// capHeader and capData are the kernel's structures for capget and capset (version 3: two data words).
type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	effective   uint32
	permitted   uint32
	inheritable uint32
}

// Start starts cmd on a thread whose ambient capability set has been cleared. If the clear fails, the
// command is not started.
func Start(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("spawn: clearing the ambient capability set before start: %w", errno)
	}
	if err := clearInheritable(); err != nil {
		return err
	}
	return cmd.Start()
}

// clearInheritable empties the calling thread's inheritable set and keeps its effective and permitted
// sets. An inheritable capability survives exec for a child only when the child's file also grants it,
// and a clear ambient set does not stop that; emptying the inheritable set does.
func clearInheritable() error {
	hdr := capHeader{version: linuxCapabilityVersion3}
	var data [2]capData
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return fmt.Errorf("spawn: reading capabilities before start: %w", errno)
	}
	for i := range data {
		data[i].inheritable = 0
	}
	hdr = capHeader{version: linuxCapabilityVersion3}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); errno != 0 {
		return fmt.Errorf("spawn: clearing the inheritable capability set before start: %w", errno)
	}
	return nil
}

// Run starts cmd with Start and waits for it, as exec.Cmd.Run does.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	return cmd.Wait()
}
