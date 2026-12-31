//go:build !linux

package telemetrytest

import "os/exec"

// setParentDeathSignal does nothing: only Linux has a parent-death signal. The container tests that
// start a reader run on Linux.
func setParentDeathSignal(*exec.Cmd) {}
