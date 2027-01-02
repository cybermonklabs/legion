//go:build !linux

package serviceend

import "syscall"

func unsent(syscall.Conn) bool { return false }

func dropUnsent(syscall.Conn) {}
