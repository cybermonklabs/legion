package pmdoc

import "sync/atomic"

const DisplayTreeVersion = 11

var displayTreeVersionNow = func() *atomic.Int64 {
	version := &atomic.Int64{}
	version.Store(DisplayTreeVersion)
	return version
}()

func DisplayTreeVersionNow() int { return int(displayTreeVersionNow.Load()) }

func SetDisplayTreeVersionForTest(version int) (restore func()) {
	previous := displayTreeVersionNow.Swap(int64(version))
	return func() { displayTreeVersionNow.Store(previous) }
}
