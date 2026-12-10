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

// SetLockingDeadlineForTest sets the Deadline of s's lock discipline (locking) to d: the end that
// three bounds of pgmigrate's runner take in place of their durations (pgmigrate.Locking.Deadline),
// the restore of a concurrent build's or drop's session settings and the rollback and close of a
// lock holder's diagnosis, each pgmigrate's diagnosisCleanupTimeout, and that diagnosis's reads,
// pgmigrate.LockTimeout. It changes no other bound and no clock: the runner's timers, its lock
// watch, its retry budget and the store's own pauses keep the Clock s has. A test-support package
// outside this one cannot reach the field, so storetest sets it through this call on each store
// it makes: to the moment its test's waits give up (testwait.GiveUpAt), or, for a store of a
// template's build, to TestMain's (testwait.MainGiveUpAt). It changes s alone: every other Store
// keeps its own Deadline, and a Store Open returns keeps the zero value, which keeps each of the
// three its production duration. The field has no lock, so the caller sets it before s runs
// anything that reads it.
func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }
