//go:build unix && !linux

package process

// clearAmbientCapabilities has no ambient set to clear off Linux.
func clearAmbientCapabilities() error { return nil }
