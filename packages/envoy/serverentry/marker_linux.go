//go:build testhooks && linux

package serverentry

import "syscall"

func markParsingEnded() {
	markerCalls.Add(1)
	_, err := syscall.Openat(-1, MarkerName, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	markerErr.Store(&err)
}
