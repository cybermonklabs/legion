package embedqueue

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// openSmallCoverageCorpus, copyForServerStart and dropScaleDatabase, whose only change is
// testdbcost's measurement, do the same database work with the recorder set and unset
// (packages/envoy/testdbcost/setunset): the same values and errors, and the same statements in the
// same order. In each copy of the binary the scenario clones the small corpus, copies the clone for
// a server's start and drops the copy, printing what each database holds and its settings. Before
// each copy and drop it waits, on a connection of its own to the server itself
// (setunset.Upstream), until the server has ended the backends of the pools it closed, so each
// helper's own wait for no session (awaitNoSessionOn) reads once. measureCoverageAtScale and
// rebuildWindowIndexes are not here: each answers elapsed times, which no two runs share.
//
// The corpus's migrate runs with the runner's lock watch left out (openSmallCoverageCorpusOn), on
// a clocktest.Fake that nothing moves, in both modes: whether the watch dials a connection of its
// own, and what it reads on it, depends on timing, which the recorder moves
// (store.SetLockingClockForTest says how). pgmigrate's own tests cover the watch instead:
// TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
//
// Every pool the scenario's helpers open pings each connection on every acquire, in both modes
// (store.PingEveryAcquireForTest): the pool of the store the corpus's migrate writes through
// (openSmallCoverageCorpusOn), and storetest's admin pool and clone's store, which its TestMain
// (storetest.Main) gives that policy in a copy. Under pgxpool's own policy, which every other run
// of the binary keeps, a pool pings a connection only where it sat idle more than a second, so
// whether an acquire pinged would turn on the copy's timing. Every ping is still sent and compared.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{storetest.DatabaseURLEnv},
		Spans:     []string{"seed embedqueue.openSmallCoverageCorpus", "create embedqueue.copyForServerStart", "drop embedqueue.dropScaleDatabase"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			server := os.Getenv(storetest.DatabaseURLEnv)
			admin, err := pgx.Connect(ctx, serverDatabaseURL(t, server, "postgres"))
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close(ctx)
			observer, err := pgx.Connect(ctx, setunset.Upstream(t, storetest.DatabaseURLEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(ctx)
			// Wait outside the comparison for closed sockets' server backends, so the helpers'
			// own awaitNoSessionOn calls each see the settled database on their first reading.
			settled := func(t *testing.T, database string) {
				t.Helper()
				testwait.Until(t, "the closed backends of "+database+" to end", func() (int, bool) {
					var n int
					if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1 and backend_type <> 'autovacuum worker'", database).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n, n == 0
				})
			}
			var name string
			t.Run("corpus and server copy", func(t *testing.T) {
				database := openSmallCoverageCorpusOn(t, clocktest.New(time.Unix(0, 0).UTC()), store.PingEveryAcquireForTest)
				name = database.Pool.Config().ConnConfig.Database
				var issues, embeddings int
				err := database.Pool.QueryRow(ctx, "select (select count(*) from issues), (select count(*) from embeddings)").Scan(&issues, &embeddings)
				setunset.Value(t, "openSmallCoverageCorpus: %s, %d issues, %d embeddings, %v", setunset.Normalize(name), issues, embeddings, err)
				if err != nil {
					t.Fatal(err)
				}
				database.Pool.Close()
				settled(t, name)
				copyForServerStart(t, admin, server, name)
				copied := name + "_serve"
				t.Cleanup(func() { dropScaleDatabase(t, admin, copied) })
				conn, err := pgx.Connect(ctx, serverDatabaseURL(t, server, copied))
				if err != nil {
					t.Fatal(err)
				}
				var jit, synchronous string
				err = conn.QueryRow(ctx, "select (select count(*) from issues), (select count(*) from embeddings), current_setting('jit'), current_setting('synchronous_commit')").Scan(&issues, &embeddings, &jit, &synchronous)
				conn.Close(ctx)
				setunset.Value(t, "copyForServerStart: %s, %d issues, %d embeddings, jit %s, synchronous_commit %s, %v", setunset.Normalize(copied), issues, embeddings, jit, synchronous, err)
				if err != nil {
					t.Fatal(err)
				}
				settled(t, copied)
			})
			storetest.WaitForDrops(t)
			var remains bool
			err = admin.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name+"_serve").Scan(&remains)
			setunset.Value(t, "dropScaleDatabase: copy remains %t, %v; corpus drop finished", remains, err)
			if err != nil {
				t.Fatal(err)
			}
		},
	})
}
