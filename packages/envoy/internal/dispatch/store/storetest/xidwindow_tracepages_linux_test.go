//go:build !race

package storetest

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// xidBurstLogs is how many trace events the burst of TestTheTracersEventsInAWindowTouchNoFreshPage
// writes: each empty log is a few bytes of the thread's buffer, so these fill more than three of
// the runtime's 64 KiB trace buffers, and the thread takes a buffer from the pool at least three
// times.
const xidBurstLogs = 1 << 15

// xidTracerFound says how the hold found the tracer's memory (xidTracerRanges).
func xidTracerFound(named bool) string {
	if named {
		return "found by the runtime's names"
	}
	return "found as what was mapped since the trace started, no mapping carrying the runtime's names"
}

// xidRequireFaultCounter stops the calling test where the kernel does not count the calling
// thread's page faults: it writes one byte to a page it has just mapped, which is a fault on every
// kernel that counts them, and reads the thread's ru_minflt either side. A count that did not move
// is a counter that cannot fail a check of none, so the test skips naming it, and fails on GitHub
// Actions, whose runners count faults (testdb.SkipOutsideCI).
func xidRequireFaultCounter(t *testing.T) {
	t.Helper()
	page, err := unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		t.Fatalf("map a page to count this thread's faults on: %v", err)
	}
	defer unix.Munmap(page)
	var before, after unix.Rusage
	xidThreadRusage(&before)
	page[0] = 1
	xidThreadRusage(&after)
	if after.Minflt == before.Minflt {
		testdb.SkipOutsideCI(t, "this kernel does not count a thread's page faults: ru_minflt stayed %d when this thread wrote a page it had just mapped, so a burst's count of none would prove nothing", before.Minflt)
	}
}

// xidTouchSignalStack sends the calling thread a SIGURG, which the runtime takes as a preemption
// request, and, with none made, ignores: the kernel writes the signal's frame onto the thread's
// signal stack, so the frame of a later preemption lands on pages already present.
func xidTouchSignalStack() {
	unix.Tgkill(unix.Getpid(), unix.Gettid(), unix.SIGURG)
}

// xidThreadRusage reads the calling thread's resource usage with a raw system call, which the
// execution tracer writes no event for.
func xidThreadRusage(usage *unix.Rusage) {
	unix.RawSyscall(unix.SYS_GETRUSAGE, uintptr(unix.RUSAGE_THREAD), uintptr(unsafe.Pointer(usage)), 0)
}

// xidLateCommitLock is the advisory lock TestACommitThatEndsAfterTheCaptureIsInsideTheTrace holds
// while its late COMMIT's trigger waits for it. Advisory locks are the database's, and the row's
// database is its own (Empty), so no other test takes it.
const xidLateCommitLock = 6340
