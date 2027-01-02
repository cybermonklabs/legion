//go:build testhooks

package serverentry

import "sync/atomic"

var (
	markerCalls atomic.Int32
	markerErr   atomic.Pointer[error]
)

func checkRead(parsed bool, name string) {
	if !parsed {
		panic("serverentry: read of " + name + " before argument parsing ended")
	}
}

func resetMarker() {
	markerCalls.Store(0)
	markerErr.Store(nil)
}
