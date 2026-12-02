//go:build testhooks

package pmdoc

import "sync/atomic"

// The tagged build can stand at a different version so a test can drive the background fill.
var displayTreeVersionNow = func() *atomic.Int64 {
	version := &atomic.Int64{}
	version.Store(DisplayTreeVersion)
	return version
}()

func DisplayTreeVersionNow() int { return int(displayTreeVersionNow.Load()) }

// SetDisplayTreeVersionForTest stands this process at version, the way a deploy of a build with a
// higher constant does, until the function it answers puts the version it found back. It is for
// tests alone: no server changes the version it runs at, and a caller outside a test would leave
// readers served trees two builds disagree about.
func SetDisplayTreeVersionForTest(version int) (restore func()) {
	previous := displayTreeVersionNow.Swap(int64(version))
	return func() { displayTreeVersionNow.Store(previous) }
}
