//go:build cgo && !linux

package mdengine

import "time"

func threadCPUTime() func() time.Duration {
	began := time.Now()
	return func() time.Duration { return time.Since(began) }
}
