//go:build amd64 || arm64

package fanouttest

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// These are seccomp_data, seccomp_notif and seccomp_notif_resp of linux/seccomp.h, with its two requests.
type heldCall struct {
	id          uint64
	pid, flags  uint32
	number      int32
	arch        uint32
	instruction uint64
	args        [6]uint64
}

type heldAnswer struct {
	id    uint64
	value int64
	errno int32
	flags uint32
}

const (
	askHeldCall    = 0xc0502100
	answerHeldCall = 0xc0182101
	letItRun       = 1
)

// syncCalls asks the listener about each call that makes the disk keep what was written: fsync, fdatasync, and
// the opening of a file for synced writes, which a server does once for each small file that it writes whole.
func syncCalls() []unix.SockFilter {
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		arch = unix.AUDIT_ARCH_AARCH64
	}
	const numberAt, archAt, openFlagsAt = 0, 4, 32
	const load, equal, anyOf, give = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, unix.BPF_RET | unix.BPF_K
	return []unix.SockFilter{
		{Code: load, K: archAt},
		{Code: equal, K: arch, Jf: 6},
		{Code: load, K: numberAt},
		{Code: equal, K: unix.SYS_FSYNC, Jt: 5},
		{Code: equal, K: unix.SYS_FDATASYNC, Jt: 4},
		{Code: equal, K: unix.SYS_OPENAT, Jf: 2},
		{Code: load, K: openFlagsAt},
		{Code: anyOf, K: unix.O_SYNC, Jt: 1},
		{Code: give, K: unix.SECCOMP_RET_ALLOW},
		{Code: give, K: unix.SECCOMP_RET_USER_NOTIF},
	}
}

// take holds the synced writes of the calling thread. Without WAIT_KILLABLE_RECV each signal, of which Go's
// runtime sends many, would make a write begin its wait anew.
func (h *syncHold) take() error {
	calls := syncCalls()
	program := unix.SockFprog{Len: uint16(len(calls)), Filter: &calls[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("give up new rights: %w", err)
	}
	listener, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_NEW_LISTENER|unix.SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV, uintptr(unsafe.Pointer(&program)))
	if errno != 0 {
		return fmt.Errorf("hold the synced writes with seccomp, which needs Linux 5.19 and a container that allows the call: %w", errno)
	}
	go h.answer(int(listener))
	return nil
}

func (h *syncHold) answer(listener int) {
	var held sync.WaitGroup
	defer func() {
		held.Wait()
		_ = unix.Close(listener)
	}()
	for {
		ready := []unix.PollFd{{Fd: int32(listener), Events: unix.POLLIN}}
		if _, err := unix.Poll(ready, -1); errors.Is(err, unix.EINTR) {
			continue
		} else if err != nil || ready[0].Revents&unix.POLLIN == 0 {
			return
		}
		var call heldCall
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(listener), askHeldCall, uintptr(unsafe.Pointer(&call))); errno == unix.EINTR || errno == unix.ENOENT {
			continue
		} else if errno != 0 {
			return
		}
		held.Go(func() {
			time.Sleep(time.Duration(h.wait.Load()))
			answer := heldAnswer{id: call.id, flags: letItRun}
			_, _, _ = unix.Syscall(unix.SYS_IOCTL, uintptr(listener), answerHeldCall, uintptr(unsafe.Pointer(&answer)))
		})
	}
}
