//go:build amd64 || arm64

package fanouttest

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// These are seccomp_data, seccomp_notif and seccomp_notif_resp of linux/seccomp.h.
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
		{Code: equal, K: arch, Jf: 8},
		{Code: load, K: numberAt},
		{Code: equal, K: unix.SYS_FSYNC, Jt: 5},
		{Code: equal, K: unix.SYS_FDATASYNC, Jt: 4},
		{Code: equal, K: unix.SYS_OPENAT, Jf: 2},
		{Code: load, K: openFlagsAt},
		{Code: anyOf, K: unix.O_SYNC, Jt: 1},
		{Code: give, K: unix.SECCOMP_RET_ALLOW},
		{Code: give, K: unix.SECCOMP_RET_USER_NOTIF},
		{Code: give, K: unix.SECCOMP_RET_KILL_PROCESS},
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
	go func() {
		h.answer(kernelWrites(listener))
		_ = unix.Close(int(listener))
	}()
	return nil
}

type kernelWrites int

func (w kernelWrites) next(until time.Time) (uint64, bool, error) {
	var within *unix.Timespec
	if !until.IsZero() {
		left := unix.NsecToTimespec(max(0, time.Until(until).Nanoseconds()))
		within = &left
	}
	ready := []unix.PollFd{{Fd: int32(w), Events: unix.POLLIN}}
	if n, err := unix.Ppoll(ready, within, nil); errors.Is(err, unix.EINTR) || err == nil && n == 0 {
		return 0, false, nil
	} else if err != nil {
		return 0, false, err
	}
	if got := ready[0].Revents; got&unix.POLLIN == 0 {
		if got == unix.POLLHUP {
			return 0, false, io.EOF
		}
		return 0, false, fmt.Errorf("the poll gives the events %#x", got)
	}
	var call heldCall
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(w), unix.SECCOMP_IOCTL_NOTIF_RECV, uintptr(unsafe.Pointer(&call))); errno == unix.EINTR || errno == unix.ENOENT {
		return 0, false, nil
	} else if errno != 0 {
		return 0, false, errno
	}
	return call.id, true, nil
}

func (w kernelWrites) letRun(call uint64) error {
	answer := heldAnswer{id: call, flags: unix.SECCOMP_USER_NOTIF_FLAG_CONTINUE}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(w), unix.SECCOMP_IOCTL_NOTIF_SEND, uintptr(unsafe.Pointer(&answer))); errno != 0 {
		return errno
	}
	return nil
}
