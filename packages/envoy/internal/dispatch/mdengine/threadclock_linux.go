//go:build cgo && linux

package mdengine

import (
	"time"

	"golang.org/x/sys/unix"
)

// threadCPUTime answers a reader of the CPU time the calling thread has spent since now, which
// another goroutine may call. The caller holds its goroutine on its thread for as long as it reads.
//
// Linux names each thread's CPU clock by the thread's id, as glibc's pthread_getcpuclockid makes the
// id: MAKE_THREAD_CPUCLOCK(tid, CPUCLOCK_SCHED), the bitwise complement of the id shifted left by 3,
// with the per-thread bit (4) and the scheduler clock (2). Where that clock cannot be read, the
// reader counts wall time instead, which is never less than the thread's CPU time, so the limit
// stops a call no later than it would.
func threadCPUTime() func() time.Duration {
	clock := int32(^uint32(unix.Gettid())<<3) | 6
	read := func() (time.Duration, bool) {
		var spec unix.Timespec
		if unix.ClockGettime(clock, &spec) != nil {
			return 0, false
		}
		return time.Duration(spec.Nano()), true
	}
	start, ok := read()
	began := time.Now()
	if !ok {
		return func() time.Duration { return time.Since(began) }
	}
	return func() time.Duration {
		if now, ok := read(); ok {
			return now - start
		}
		return time.Since(began)
	}
}
