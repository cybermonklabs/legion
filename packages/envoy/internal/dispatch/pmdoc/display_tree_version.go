package pmdoc

import "sync/atomic"

// A change to the shipped manifest that changes what the display read keeps typed raises it too,
// whether or not the golden's corpus holds such a block: a content_versions entry keeps typed a block
// whose children follow the wider rule, which a tree stored before the entry holds as a fence.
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
