//go:build cgo && !linux

package mdengine

import "time"

// threadCPUTime answers a reader of the time spent since now. Outside Linux a thread's CPU clock has
// no id another thread can read, so the limit counts wall time, which is never less than the
// thread's CPU time: the limit stops a call no later than a CPU clock would, and sooner where the
// thread waits for a CPU.
func threadCPUTime() func() time.Duration {
	began := time.Now()
	return func() time.Duration { return time.Since(began) }
}
