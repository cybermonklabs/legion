package main

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const serverLogPipeBytes = 1 << 20

func serverLogProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func growServerLogPipe(pipe *os.File) {
	raw, err := pipe.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) { _, _ = unix.FcntlInt(fd, unix.F_SETPIPE_SZ, serverLogPipeBytes) })
}
