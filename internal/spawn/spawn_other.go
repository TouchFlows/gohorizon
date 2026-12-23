//go:build !linux

package spawn

import "os/exec"

// Start starts cmd. Ambient capabilities are a Linux notion, so nothing is cleared here.
func Start(cmd *exec.Cmd) error { return cmd.Start() }

// Run starts cmd and waits for it, as exec.Cmd.Run does.
func Run(cmd *exec.Cmd) error { return cmd.Run() }
