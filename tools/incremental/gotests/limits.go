package main

import (
	"runtime"
	"syscall"
	"unsafe"
)

// holdLimits ends what the Go runtime does each second while a program runs: it counts the processors again, and for that asks
// the kernel and reads the files with the limit of the container, which it keeps open. The recorder sees no single read, so to
// it an open file is one that a test may use. The number stays as it was at the start, which is what the plug-in's question
// about processors says, and a copy takes the place of each such file, for a program that has the runtime count once more.
//
// Two programs do this: the one that makes the marks (marked.go), and the test binary, where this file is a part of the
// package early.
//
// The runtime opened a file here if the file has the flag that closes it when a program starts: one that an earlier program
// left open does not have it, and no other code has run yet. It says false where such a file is still open.
func holdLimits() bool {
	// With a number set, the runtime counts no more. The same number changes nothing else.
	runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	memfd := map[string]uintptr{"amd64": 319, "arm64": 279}[runtime.GOARCH]
	for fd := 3; fd < 64; fd++ {
		flags, _, gone := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		var file syscall.Stat_t
		if gone != 0 || flags&syscall.FD_CLOEXEC == 0 || syscall.Fstat(fd, &file) != nil || file.Mode&syscall.S_IFMT != syscall.S_IFREG {
			continue
		}
		var text [256]byte
		size, err := syscall.Pread(fd, text[:], 0)
		if err != nil || size == len(text) || memfd == 0 {
			return false
		}
		name := [...]byte{'l', 'i', 'm', 'i', 't', 0}
		copied, _, failed := syscall.RawSyscall(memfd, uintptr(unsafe.Pointer(&name[0])), 0, 0)
		if failed != 0 {
			return false
		}
		if n, err := syscall.Pwrite(int(copied), text[:size], 0); err != nil || n != size {
			return false
		}
		if syscall.Dup3(int(copied), fd, syscall.O_CLOEXEC) != nil || syscall.Close(int(copied)) != nil {
			return false
		}
	}
	return true
}
