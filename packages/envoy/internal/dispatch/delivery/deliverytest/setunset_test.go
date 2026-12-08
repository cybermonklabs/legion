package deliverytest

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// Seed, whose only change is testdbcost's measurement, does the same database work with the
// recorder set and unset (packages/envoy/testdbcost/setunset): the same values and errors, and the
// same statements in the same order. In each copy of the binary the scenario migrates a database of
// its own and seeds one day of the delivery history from a fixed seed. It prints the Fixture.
//
// The migrate runs with the runner's lock watch left out, on a clocktest.Fake that nothing moves,
// in both modes: whether the watch dials a connection of its own, and what it reads on it, depends
// on timing, which the recorder moves (store.SetLockingClockForTest says how). pgmigrate's own
// tests cover the watch instead: TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
//
// Its store's pool pings each connection on every acquire, in both modes
// (store.PingEveryAcquireForTest): under pgxpool's own policy, which store.Open keeps, a pool pings
// a connection only where it sat idle more than a second, so whether the migrate's first acquire
// pinged after Open's own ping would turn on the copy's timing. Every ping is still sent and
// compared.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"seed deliverytest"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			database, err := store.OpenConfiguredForTest(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "delivery_setunset"), store.PingEveryAcquireForTest)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			store.SetLockingClockForTest(database, clocktest.New(time.Unix(0, 0).UTC()))
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			fixture := Seed(t, database.Pool, deliveryseed.Spec{Days: 1, Seed: 7830})
			text, err := json.Marshal(fixture)
			setunset.Value(t, "Seed: %s; encoding: %v", text, err)
			if err != nil {
				t.Fatal(err)
			}
		},
	})
}
