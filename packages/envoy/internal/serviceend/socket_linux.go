package serviceend

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func unsent(socket syscall.Conn) bool {
	queued := false
	control(socket, func(fd int) {
		if size, err := unix.IoctlGetInt(fd, unix.SIOCOUTQ); err != nil || size == 0 {
			return
		}
		info, err := unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO)
		queued = err == nil && info.State != unix.BPF_TCP_CLOSE
	})
	return queued
}

func dropUnsent(socket syscall.Conn) {
	control(socket, func(fd int) {
		_ = unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1})
	})
}

func control(socket syscall.Conn, ask func(fd int)) {
	if raw, err := socket.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { ask(int(fd)) })
	}
}
