//go:build cgo && linux

package mdengine

import (
	"time"

	"golang.org/x/sys/unix"
)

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
