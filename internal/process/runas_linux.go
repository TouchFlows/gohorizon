//go:build linux

package process

import (
	"fmt"
	"syscall"
)

const (
	prCapAmbient         = 47 // PR_CAP_AMBIENT
	prCapAmbientClearAll = 4  // PR_CAP_AMBIENT_CLEAR_ALL
)

// clearAmbientCapabilities empties the ambient set. Ambient capabilities survive an exec, so this
// is what keeps a worker from inheriting the supervisor's capabilities.
func clearAmbientCapabilities() error {
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("run_as: clearing the ambient capability set: %w", errno)
	}
	return nil
}
