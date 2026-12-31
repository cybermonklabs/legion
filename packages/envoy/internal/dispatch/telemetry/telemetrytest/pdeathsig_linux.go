package telemetrytest

import (
	"os/exec"
	"syscall"
)

// setParentDeathSignal has the kernel send command SIGTERM when the test binary that started it
// dies.
func setParentDeathSignal(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
