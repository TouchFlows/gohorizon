//go:build !unix

package process

import (
	"errors"
	"os/exec"
)

// ResolveRunAs refuses a run_as account on platforms without Unix credentials. An empty name is
// no switch and is allowed everywhere.
func ResolveRunAs(name string) (*RunAs, error) {
	if name == "" {
		return nil, nil
	}
	return nil, errors.New("run_as is only supported on Unix")
}

// CheckRunAsRights has nothing to check without a run_as account.
func CheckRunAsRights() error { return nil }

// RunAs is never resolved on this platform. It carries the same fields as the Unix type so code that
// reads them (adoption, the launch spec) builds everywhere.
type RunAs struct {
	Name   string
	UID    uint32
	GID    uint32
	Groups []uint32
	Home   string
}

func applyRunAs(cmd *exec.Cmd, r *RunAs, extra []string) {}
