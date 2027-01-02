//go:build linux && testhooks

package store

import (
	"errors"
	"net"
	"syscall"
	"time"
)

func epollWakesOnPeerCloseAlone() (bool, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return false, err
	}
	defer listener.Close()
	dialed, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		return false, err
	}
	defer dialed.Close()
	accepted, err := listener.Accept()
	if err != nil {
		return false, err
	}
	defer accepted.Close()
	raw, err := accepted.(*net.TCPConn).SyscallConn()
	if err != nil {
		return false, err
	}
	epoll, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return false, err
	}
	defer syscall.Close(epoll)
	var added error
	if err := raw.Control(func(fd uintptr) {
		added = syscall.EpollCtl(epoll, syscall.EPOLL_CTL_ADD, int(fd), &syscall.EpollEvent{Events: syscall.EPOLLRDHUP, Fd: int32(fd)})
	}); err != nil {
		return false, err
	}
	if added != nil {
		return false, added
	}
	if err := dialed.Close(); err != nil {
		return false, err
	}
	events := make([]syscall.EpollEvent, 1)
	end := time.Now().Add(2 * time.Second)
	for {
		left := time.Until(end)
		if left <= 0 {
			return false, nil
		}
		n, err := syscall.EpollWait(epoll, events, int(left.Milliseconds())+1)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return n > 0, err
	}
}
