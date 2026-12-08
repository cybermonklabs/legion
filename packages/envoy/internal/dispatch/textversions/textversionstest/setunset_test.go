package textversionstest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// SeedProject, SeedIssue, WriteIssue and WriteProductionShape, whose only change is testdbcost's
// measurement, do the same database work with the recorder set and unset
// (packages/envoy/testdbcost/setunset): the same values and errors, and the same statements in the
// same order. In each copy of the binary the scenario migrates a database of its own, seeds ACME-1
// (SeedIssue, which calls SeedProject) and writes ACME-2's events (WriteIssue); then it migrates a
// second database, seeds the project there (SeedProject) and writes the production shape at its
// least scale (WriteProductionShape), whose issues would collide with the first database's ACME-1
// and ACME-2. It prints the project and issue it read back, what WriteIssue answered and what the
// production shape wrote.
//
// Both migrates run with the runner's lock watch left out, on a clocktest.Fake that nothing moves,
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
		Spans: []string{"seed textversionstest.SeedProject", "seed textversionstest.SeedIssue", "seed textversionstest.WriteIssue",
			"seed textversionstest.WriteProductionShape"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			unmoved := clocktest.New(time.Unix(0, 0).UTC())
			database, err := store.OpenConfiguredForTest(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "textversions_setunset"), store.PingEveryAcquireForTest)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			store.SetLockingClockForTest(database, unmoved)
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			SeedIssue(t, database) // SeedIssue calls SeedProject before InsertIssue.
			var projectName, defaultAssignee string
			err = database.Pool.QueryRow(ctx, "select name, default_assignee from projects where key = $1", Project).Scan(&projectName, &defaultAssignee)
			setunset.Value(t, "SeedProject's row: name %s, default_assignee %s, %v", projectName, defaultAssignee, err)
			if err != nil {
				t.Fatal(err)
			}
			var project, title string
			err = database.Pool.QueryRow(ctx, "select project_key, title from issues where key = $1", Issue).Scan(&project, &title)
			setunset.Value(t, "SeedIssue and SeedProject: %s, %s, %v", project, title, err)
			if err != nil {
				t.Fatal(err)
			}
			written := WriteIssue(t, database, events.NewBroker(), 2)
			setunset.Value(t, "WriteIssue: %+v", written)

			shaped, err := store.OpenConfiguredForTest(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "textversions_setunset_shape"), store.PingEveryAcquireForTest)
			if err != nil {
				t.Fatal(err)
			}
			defer shaped.Pool.Close()
			store.SetLockingClockForTest(shaped, unmoved)
			if err := shaped.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			SeedProject(t, shaped)
			shape := WriteProductionShape(t, shaped, events.NewBroker(), shapeSpecials)
			setunset.Value(t, "WriteProductionShape: %d issues, %d events, %d differing versions, halved version %d, no-markdown version %d",
				len(shape.Issues), shape.Events, len(shape.Differing), shape.Halved.Number, shape.NoMarkdown.Number)
		},
	})
}
