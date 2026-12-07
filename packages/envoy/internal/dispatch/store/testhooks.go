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

// SetLockingClockForTest sets the Clock of s's lock discipline (Store.locking) to c, a nil c being
// the real clock, as Open leaves it: the clock of the runner's timers, which pgmigrate reads from
// it (the pause between attempts, the lock watch, the bounds of a holder's diagnosis and of a
// concurrent build's restore), and of the store's own that clk reads. No deployment calls it; it
// is for a test outside the package, which cannot reach the field.
//
// A set-and-unset scenario (packages/envoy/testdbcost/setunset) gives the store of each migrate its
// copies run a clocktest.Fake that nothing moves, on which the runner's lock watch never reads and
// so never dials, in either mode. On the real clock the watch opens a connection of its own only
// once a statement outlasts its first tick (200 ms, 80 ms for the first lock, 12 s for a
// concurrent build), and reads lock waits on it until the statement returns: whether it dials, and
// what it reads, depends on timing, which the recorder moves. pgmigrate's own tests cover the watch
// instead: its dial, its readings and its stop (TestACancelAfterTheLockWaitEndedIsNoLockTimeout);
// its reading of a first lock's wait, and the holder's diagnosis
// (TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout); the bound of that
// diagnosis (TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish); its readings on the real clock
// (TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout); and which of its readings it keeps
// (TestObserveNamesOnlyAHolderTheLatestReadingsSupport).
//
// On that fake no other timer of the migrate fires either. Each lock wait is still bounded by the
// lock_timeout Postgres counts, and the restore after a concurrent build by Postgres's answer, but
// the pause RetryLockTimeouts makes after a timed-out attempt, and lockMigrations' pause while
// another runner holds the migration key, end only with the migrate's context, so a copy that met
// either would wait until its test binary's -timeout ends it. A copy migrates databases of its own
// one at a time, so it meets neither unless something else holds a lock in them, and either one
// would make the two modes differ on the real clock as well.
func SetLockingClockForTest(s *Store, c clock.Clock) { s.locking.Clock = c }
