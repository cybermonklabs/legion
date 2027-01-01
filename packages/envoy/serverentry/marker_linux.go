//go:build testhooks && linux

package serverentry

import "syscall"

func markParsingEnded() { _, _ = syscall.Openat(-1, MarkerName, syscall.O_RDONLY|syscall.O_CLOEXEC, 0) }
