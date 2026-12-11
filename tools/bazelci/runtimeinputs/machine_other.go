//go:build !linux

package runtimeinputs

// machine reads the system's machine name where the Linux uname syscall is not available.
func machine() (string, error) {
	return output("uname", "-m")
}
