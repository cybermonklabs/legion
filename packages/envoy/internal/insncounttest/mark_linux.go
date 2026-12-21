package insncounttest

import "syscall"

// markSyscall and markCookie make a mark the insnwin plugin reads (bazel/qemu/insnwin.c's
// INSNWIN_SYSCALL and INSNWIN_COOKIE): a system call no Linux defines, which QEMU and the kernel
// both answer ENOSYS, whose second argument names the window and whose third is 0 at its start and
// 1 at its end.
const (
	markSyscall = 32767
	markCookie  = 0x5eed
)

func mark(window uint64, end uintptr) {
	syscall.RawSyscall(markSyscall, markCookie, uintptr(window), end)
}
