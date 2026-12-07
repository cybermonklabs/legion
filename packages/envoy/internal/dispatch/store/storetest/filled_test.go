package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// filledRuns numbers the templates this file's rows make. A Filled's template is made once per
// key in the test binary, so a row that named the same key in each run under -count would make it
// in its first run only, and every later run would read what the first one made.
var filledRuns atomic.Int64

// filledKey is a key that no other test names, nor another run of t's row: t's name and the
// run's number.
func filledKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), filledRuns.Add(1))
}

// leftOpenApplication and leftOpenQuery are what the session a Fill leaves open names itself and
// last ran, which the template's error must quote.
const (
	leftOpenApplication = "storetest left open"
	leftOpenQuery       = "select 'left open by its Fill'"
)

// A Fill that returns with a session of its own still connected to its template fails the template
// at once, with an error that names the Filled's key and the session: its application_name, its
// state and its query. Without the check (noSessionLeftOpen) each clone of the template waits
// Postgres's five seconds and fails with an error that names only the template's random database
// ("is being accessed by other users"), which this row's assertions do not find. The session is
// either a connection the Fill opens on database's configuration or a pool it opens from it: the
// second copies the record of closed connections the store's pools keep (fillThroughStore), and a
// pool left open closes nothing, so the record must not excuse it. The store's own connections
// close as the Fill returns, and the error names the one session the Fill left, not theirs. A
// second test that asks for the template gets the same error, with no Fill run again. The row
// closes what the Fill left once it ends, so Run can drop the template.
func TestAFillThatLeavesASessionOpenFailsItsTemplateNamingTheKeyAndTheSession(t *testing.T) {
	t.Parallel()
	for _, leave := range []struct {
		name string
		// open leaves a session connected to the template, and answers what closes it.
		open func(ctx context.Context, database *store.Store) (func(), error)
	}{
		{"a connection of its own", func(ctx context.Context, database *store.Store) (func(), error) {
			config := database.Pool.Config().ConnConfig
			config.RuntimeParams["application_name"] = leftOpenApplication
			connection, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				return nil, err
			}
			closeConnection := func() { _ = connection.Close(context.Background()) }
			if _, err := connection.Exec(ctx, leftOpenQuery); err != nil {
				return closeConnection, err
			}
			return closeConnection, nil
		}},
		{"a pool opened from database's configuration", func(ctx context.Context, database *store.Store) (func(), error) {
			config := database.Pool.Config()
			config.ConnConfig.RuntimeParams["application_name"] = leftOpenApplication
			pool, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				return nil, err
			}
			if _, err := pool.Exec(ctx, leftOpenQuery); err != nil {
				return pool.Close, err
			}
			return pool.Close, nil
		}},
	} {
		t.Run(leave.name, func(t *testing.T) {
			t.Parallel()
			// Where no database is named this skips t on its own goroutine: fatalOf runs
			// OpenFilled on another, where a skip would not end the row.
			ready(t)
			var closeWhatWasLeft func()
			testcleanup.Add(t, func() {
				if closeWhatWasLeft != nil {
					closeWhatWasLeft()
				}
			})
			filled := Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
				var err error
				closeWhatWasLeft, err = leave.open(ctx, database)
				return err
			}}
			failure := fatalOf(t, func(t testing.TB) { OpenFilled(t, filled) })
			if failure == "" {
				t.Fatal("OpenFilled cloned a template whose Fill left a session connected to it; want it to fail naming the key and the session")
			}
			for _, want := range []string{
				fmt.Sprintf("the Fill of Filled %q returned with 1 session(s) still connected", filled.Key),
				fmt.Sprintf("application_name %q, state %q, query %q", leftOpenApplication, "idle", leftOpenQuery),
			} {
				if !strings.Contains(failure, want) {
					t.Errorf("OpenFilled failed with %q; want it to say %q", failure, want)
				}
			}
			if again := fatalOf(t, func(t testing.TB) { OpenFilled(t, filled) }); again != failure {
				t.Errorf("a second OpenFilled of the template failed with %q; want the first one's error, %q", again, failure)
			}
			t.Logf("OpenFilled failed: %s", failure)
		})
	}
}

// A Fill is judged by the connections of its store it still holds as it returns, not by those its
// store's pools are still closing.
//
// One that returns still holding a connection fails its template at once, with an error that names
// the Filled's key and how many it holds: here a pgx.Rows of the shared pool it did not close, or a
// connection of the rooms pool (store.Pool.Rooms) it did not release. Without the check
// (heldConnections, which fillThroughStore reads) the store's Close waited forever for that
// connection, which only what the Fill left could give back: OpenFilled never returned and the row
// ran to go test's alarm, naming no key, and under MainEager the binary hung in TestMain until
// cmd/go killed it. A second test that asks for the template gets the same error, with no Fill run
// again. The row releases what the Fill kept once it ends, so the store's pools, closing on a
// goroutine of their own, close, and Run can drop the template.
//
// One that gave back every connection makes its template, and its clone answers. Here either its
// statement was cancelled as it waited for a lock (cancelStatementBehindALock): pgx closes that
// statement's connection, and pgxpool counts a connection given back closed as acquired while it
// destroys it on a goroutine of its own, so a check that read pgxpool's count would fail this row.
// Or it took a connection out with store.Pool.Dedicated, used it and closed it: pgxpool's Hijack
// runs no release tracer, so the hijacked connection stays in the count; split leaves it out
// because it is closed, and the record of closed connections takes its backend, so noSessionLeftOpen
// waits for it to end rather than take it for a session left open.
func TestAFillFailsItsTemplateForTheConnectionsItStillHoldsNotThoseItsPoolsAreStillClosing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// fill is the Fill's work on database, and answers what gives back what it kept, nil
		// where it kept nothing.
		fill func(ctx context.Context, database *store.Store) (func(), error)
		// held is how many connections of its store the Fill still holds as it returns: where
		// any is, its template fails naming the key and the count; where none is, it is made.
		held int
	}{
		{"a pgx.Rows of the shared pool left open", func(ctx context.Context, database *store.Store) (func(), error) {
			rows, err := database.Pool.Query(ctx, "select 'kept by its Fill'")
			if err != nil {
				return nil, err
			}
			return rows.Close, nil
		}, 1},
		{"a connection of the rooms pool not released", func(ctx context.Context, database *store.Store) (func(), error) {
			rooms, err := database.Pool.Rooms()
			if err != nil {
				return nil, err
			}
			connection, err := rooms.Acquire(ctx)
			if err != nil {
				return nil, err
			}
			return connection.Release, nil
		}, 1},
		{"a statement cancelled as it waited for a lock", cancelStatementBehindALock, 0},
		{"a connection Dedicated took out, used and closed", func(ctx context.Context, database *store.Store) (func(), error) {
			connection, err := database.Pool.Dedicated(ctx, dedicatedApplication)
			if err != nil {
				return nil, err
			}
			if _, err := connection.Exec(ctx, "select 'taken out by its Fill'"); err != nil {
				_ = connection.Close(ctx)
				return nil, err
			}
			return nil, connection.Close(ctx)
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// Where no database is named this skips t on its own goroutine: fatalOf runs
			// OpenFilled on another, where a skip would not end the row.
			ready(t)
			var releaseWhatWasKept func()
			testcleanup.Add(t, func() {
				if releaseWhatWasKept != nil {
					releaseWhatWasKept()
				}
			})
			filled := Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
				var err error
				releaseWhatWasKept, err = row.fill(ctx, database)
				return err
			}}
			var clone *store.Store
			failure := fatalOf(t, func(t testing.TB) { clone = OpenFilled(t, filled) })
			if row.held == 0 {
				if failure != "" {
					t.Fatalf("OpenFilled failed with %q; want the template made, since its Fill gave back every connection of its store", failure)
				}
				var answer int
				if err := clone.Pool.QueryRow(context.Background(), "select 1").Scan(&answer); err != nil {
					t.Fatalf("query the clone of the template: %v", err)
				}
				return
			}
			if failure == "" {
				t.Fatal("OpenFilled cloned a template whose Fill still held a connection of its store; want it to fail naming the key")
			}
			if want := fmt.Sprintf("the Fill of Filled %q returned with %d connection(s) of its store still held", filled.Key, row.held); !strings.Contains(failure, want) {
				t.Errorf("OpenFilled failed with %q; want it to say %q", failure, want)
			}
			if again := fatalOf(t, func(t testing.TB) { OpenFilled(t, filled) }); again != failure {
				t.Errorf("a second OpenFilled of the template failed with %q; want the first one's error, %q", again, failure)
			}
			t.Logf("OpenFilled failed: %s", failure)
		})
	}
}

// cancelledLock is the advisory lock cancelStatementBehindALock holds and asks for again. An
// advisory lock belongs to its database, and each run's template is a database of its own, so no
// other run's Fill waits for it.
const cancelledLock = 6335

// dedicatedApplication is what the connection the Dedicated row's Fill takes out names itself.
const dedicatedApplication = "storetest dedicated"

// cancelStatementBehindALock is the Fill of the row whose statement is cancelled: in a transaction
// of database it takes the advisory lock cancelledLock, asks for the same lock on another
// connection of database, on a context it cancels once that statement has queued behind the lock
// (LockWaiters, read through the holder's own connection), receives the statement's error, which
// must be its cancellation, rolls the holder back and returns, keeping nothing. Its waits are
// testwait's, in their form for a helper that has no t (InHelper, ReceiveInHelper): the Fill runs
// on fatalOf's goroutine, where a wait that failed the row would not end it, so each answers an
// error, which the template's error then carries.
func cancelStatementBehindALock(ctx context.Context, database *store.Store) (func(), error) {
	const helper = "the cancelled statement's Fill"
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	// A no-op once the holder is rolled back below; it gives the holder's connection back where
	// the Fill returns before that.
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", cancelledLock); err != nil {
		return nil, fmt.Errorf("take the advisory lock: %w", err)
	}
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(waiting, "select pg_advisory_xact_lock($1)", cancelledLock)
		answered <- err
	}()
	var early, readErr error
	answeredEarly := false
	if err := testwait.InHelper(helper, "the second statement to queue behind the Fill's advisory lock, or to answer", func() bool {
		select {
		case early = <-answered:
			answeredEarly = true
			return true
		default:
		}
		var queued int
		queued, readErr = LockWaiters(ctx, holder)
		return readErr != nil || queued > 0
	}); err != nil {
		return nil, err
	}
	if answeredEarly {
		return nil, fmt.Errorf("the second statement answered %v before it queued behind the Fill's advisory lock", early)
	}
	if readErr != nil {
		return nil, readErr
	}
	cancel()
	answer, err := testwait.ReceiveInHelper(helper, "the cancelled statement to answer", answered)
	if err != nil {
		return nil, err
	}
	if !errors.Is(answer, context.Canceled) {
		return nil, fmt.Errorf("the statement cancelled as it waited for the advisory lock answered %v; want its cancellation", answer)
	}
	return nil, holder.Rollback(ctx)
}

// A Fill that writes through database and returns with nothing of its own left open makes its
// template, though Postgres ends the backends of the connections database's pools close as it
// returns only a moment after: a check that read the template's sessions at once found them, and
// failed the template, in 12 of 20 runs of this row (store.Open's ping connection, the shared
// pool's, the rooms pool's), so each of those connections waits as it closes until its backend has
// ended (fillThroughStore), and noSessionLeftOpen waits for any whose wait gave up. The Fill holds
// eight connections of the shared pool at once, so the pool closes eight as it returns; writes one
// row through the rooms pool (store.Pool.Rooms), whose connections name themselves dispatch-rooms;
// and writes one through a pool of its own opened from database.Pool.Config(), which it closes
// before it returns. Each run makes a template of its own (filledKey), so -count=20 runs the check
// 20 times.
func TestAFillWhoseConnectionsAreStillClosingMakesItsTemplate(t *testing.T) {
	t.Parallel()
	const held = 8
	filled := Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
		if _, err := database.Pool.Exec(ctx, "create table filled_closing (n integer not null)"); err != nil {
			return err
		}
		transactions := make([]pgx.Tx, 0, held)
		defer func() {
			for _, tx := range transactions {
				_ = tx.Rollback(ctx) // a no-op on a committed transaction
			}
		}()
		for n := range held {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			transactions = append(transactions, tx)
			if _, err := tx.Exec(ctx, "insert into filled_closing values ($1)", n); err != nil {
				return err
			}
		}
		for _, tx := range transactions {
			if err := tx.Commit(ctx); err != nil {
				return err
			}
		}
		rooms, err := database.Pool.Rooms()
		if err != nil {
			return err
		}
		if _, err := rooms.Exec(ctx, "insert into filled_closing values ($1)", held); err != nil {
			return err
		}
		own, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
		if err != nil {
			return err
		}
		defer own.Close()
		_, err = own.Exec(ctx, "insert into filled_closing values ($1)", held+1)
		return err
	}}
	clone := OpenFilled(t, filled)
	var rows int
	if err := clone.Pool.QueryRow(context.Background(), "select count(*) from filled_closing").Scan(&rows); err != nil {
		t.Fatalf("read the rows the Fill wrote on the clone: %v", err)
	}
	if rows != held+2 {
		t.Fatalf("the clone holds %d rows of its Fill; want the %d it wrote", rows, held+2)
	}
}

// slowExitTables is how many temporary tables the Fill of
// TestNoBackendAFillClosedIsListedOnceItsStoreHasClosed creates on the connection it gives back or
// closes. A backend drops its temporary tables as it exits, before pg_stat_activity stops listing
// it (awaitSessionEnd), so the more it has, the longer it stays listed after its Terminate.
// Measured on the pod's PostgreSQL 18.7, five closes of each: once pgx's Close had returned, a
// backend with no temporary table stayed listed for up to 3.1 ms, one with 250 for 28 to 37 ms, 500
// for 55 to 70 ms, 1,000 for 111 to 142 ms and 2,000 for 260 to 308 ms; a read of the socket until
// the server closed it took about as long, and none of the 25 backends read so was listed after.
const slowExitTables = 1000

// slowExit creates slowExitTables temporary tables on the connection that runs it.
var slowExit = fmt.Sprintf(`do $$ begin for i in 1..%d loop execute format('create temp table slow_exit_%%s (n integer)', i); end loop; end $$`, slowExitTables)

// The backends a Fill's store closed have ended on the server as fillThroughStore returns, so
// noSessionLeftOpen's first look lists none of them, and the statements a Fill sends do not depend
// on how soon the server ends them. Each row's Fill creates slowExitTables temporary tables on one
// connection, which keeps that backend listed for about a tenth of a second after its Terminate: a
// connection of the shared pool, which the pool closes as the store closes, or one Dedicated took
// out, which the Fill closes itself. The row reads pg_stat_activity for the backends
// fillThroughStore answered as soon as it returns, on a connection of its own opened before the
// call. With awaitSessionEnd reading nothing, each of five runs failed here in both rows, each
// listing its slow backend; with it, each of five passed.
func TestNoBackendAFillClosedIsListedOnceItsStoreHasClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// slow creates the temporary tables on a connection of database's pools that it gives
		// back or closes, and answers that connection's backend pid.
		slow func(ctx context.Context, database *store.Store) (int32, error)
	}{
		{"a connection of the shared pool", func(ctx context.Context, database *store.Store) (int32, error) {
			connection, err := database.Pool.Acquire(ctx)
			if err != nil {
				return 0, err
			}
			defer connection.Release()
			_, err = connection.Exec(ctx, slowExit)
			return int32(connection.Conn().PgConn().PID()), err
		}},
		{"a connection Dedicated took out and the Fill closed", func(ctx context.Context, database *store.Store) (int32, error) {
			connection, err := database.Pool.Dedicated(ctx, dedicatedApplication)
			if err != nil {
				return 0, err
			}
			pid := int32(connection.PgConn().PID())
			_, err = connection.Exec(ctx, slowExit)
			return pid, errors.Join(err, connection.Close(ctx))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			template := Empty(t)
			ctx := context.Background()
			observer, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
			if err != nil {
				t.Fatalf("connect to the server's postgres database: %v", err)
			}
			testcleanup.Add(t, func() { _ = observer.Close(context.Background()) })
			var slow int32
			var fillReturned time.Time
			backends, fillErr := fillThroughStore(filledKey(t), template, func(ctx context.Context, database *store.Store) error {
				defer func() { fillReturned = time.Now() }()
				var err error
				slow, err = row.slow(ctx, database)
				return err
			})
			closing := time.Since(fillReturned)
			var listed []int32
			readErr := observer.QueryRow(ctx, `select coalesce(array_agg(pid order by pid), '{}') from pg_stat_activity where pid = any($1)`, backends).Scan(&listed)
			if fillErr != nil {
				t.Fatalf("fillThroughStore: %v", fillErr)
			}
			if readErr != nil {
				t.Fatalf("read pg_stat_activity for the backends fillThroughStore answered: %v", readErr)
			}
			if !slices.Contains(backends, slow) {
				t.Fatalf("fillThroughStore answered the backends %v, without %d, on which the Fill created %d temporary tables; want it among them", backends, slow, slowExitTables)
			}
			if len(listed) > 0 {
				t.Fatalf("pg_stat_activity still listed %v of the backends %v fillThroughStore answered, read as it returned %s after its Fill did; want none, since each has ended before it returns", listed, backends, closing)
			}
			t.Logf("fillThroughStore returned %s after its Fill did, and pg_stat_activity listed none of the backends %v it answered", closing, backends)
		})
	}
}
