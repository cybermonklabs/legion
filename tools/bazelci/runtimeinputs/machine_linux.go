//go:build linux

package runtimeinputs

import "syscall"

// machine returns the kernel's machine name: what uname -m prints and Python's
// platform.machine() returns, such as x86_64 or aarch64.
func machine() (string, error) {
	var name syscall.Utsname
	if err := syscall.Uname(&name); err != nil {
		return "", err
	}
	value := make([]byte, 0, len(name.Machine))
	for _, c := range name.Machine {
		if c == 0 {
			break
		}
		value = append(value, byte(c))
	}
	return string(value), nil
}
