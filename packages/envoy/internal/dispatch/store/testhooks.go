package store

import "github.com/sjawhar/envoy/internal/clock"

const LargeArgumentBytesForTest = largeArgumentBytes

// CountedArgumentBytesForTest is how many of arg's bytes argumentReleaser counts toward
// largeArgumentBytes (knownArgumentBytes), 0 for a kind it does not count. A test in package api
// reads every large write's arguments with it, so it holds those writes to the kinds the release
// counts and not to a copy of that list.
func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

// SetLockingClockForTest sets the Clock of s's lock discipline (locking) to c: the clock pgmigrate
// runs the runner's timers and bounds on, and the clock clk answers for the store's own pauses and
// readings. A test-support package outside this one cannot reach the field, so storetest sets it
// through this call on each store it makes, to a clock whose migration bounds outlast any test
// run. It changes s alone: every other Store keeps its own Clock, and a Store Open returns keeps
// the nil Clock, clock.Real(). The field has no lock, so the caller sets it before s runs anything
// that reads it.
func (s *Store) SetLockingClockForTest(c clock.Clock) { s.locking.Clock = c }
