package metrics

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// applyFillRow, whose only change is testdbcost's measurement of its rewritten migration, does the
// same database work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same
// values and errors, and the same statements in the same order. In each copy of the binary the
// scenario migrates a database of its own through the trigger migration, writes one session event
// and applies the fill-row migration through the branch that rewrites its condition: the condition
// it gives keeps the migration's own where the log was not empty when the triggers went in, and is
// "where false" where it was, so the argument applyFillRow passes is in the migration's text. It
// prints the progress row and the pairs the triggers left.
//
// The migrate runs with the runner's lock watch left out, on a clocktest.Fake that nothing moves,
// in both modes: whether the watch dials a connection of its own, and what it reads on it, depends
// on timing, which the recorder moves (store.SetLockingClockForTest says how). pgmigrate's own
// tests cover the watch instead: TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			db, err := store.OpenConfiguredForTest(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "metrics_setunset"), store.PingEveryAcquireForTest)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Pool.Close()
			store.SetLockingClockForTest(db, clocktest.New(time.Unix(0, 0).UTC()))
			if err := db.MigrateThrough(ctx, issueSessionsTriggersMigration); err != nil {
				t.Fatal(err)
			}
			keys := seedIssues(t, ctx, db.Pool, "SUN", 1)
			mustInsertEvent(t, ctx, db.Pool, keys[0], 1, sessionActor("setunset-session"), after(9))
			condition := func(emptyAtTriggers bool) string {
				if emptyAtTriggers {
					return "where false"
				}
				return fillRowCondition
			}
			applyFillRow(t, ctx, db, condition, false)
			rows, notStarted := progressRow(t, ctx, db.Pool)
			setunset.Value(t, "applyFillRow: %d progress rows, cursor not started %t", rows, notStarted)
			setunset.Value(t, "applyFillRow retained pairs: %d", countOf(t, ctx, db.Pool, "select count(*) from issue_sessions"))
		},
	})
}
