package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
// pool's, the rooms pool's), so noSessionLeftOpen waits for them. The Fill holds eight connections
// of the shared pool at once, so the pool closes eight as it returns; writes one row through the
// rooms pool (store.Pool.Rooms), whose connections name themselves dispatch-rooms; and writes one
// through a pool of its own opened from database.Pool.Config(), which it closes before it returns.
// Each run makes a template of its own (filledKey), so -count=20 runs the check 20 times.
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

// A Filled whose From is set copies From's template, not Open's, so its Fill writes on the rows
// From's Fill wrote and no Fill writes them twice. Here From's Fill makes a table and writes a row,
// and the copy's Fill writes a second: a clone of the copy holds both, a clone of From holds its
// own row alone, and From's Fill ran once, though the copy was asked for first and From's template
// made for it. A From whose template could not be made fails each test that asks for the template
// that copies it, with an error that names From's key and carries From's own, and the copy's Fill
// never runs.
func TestAFilledFromAnotherCopiesThatTemplatesRows(t *testing.T) {
	t.Parallel()
	t.Run("from a template that was made", func(t *testing.T) {
		t.Parallel()
		var fromFills atomic.Int64
		write := func(who string) func(ctx context.Context, database *store.Store) error {
			return func(ctx context.Context, database *store.Store) error {
				_, err := database.Pool.Exec(ctx, "insert into filled_from values ($1)", who)
				return err
			}
		}
		from := Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
			fromFills.Add(1)
			if _, err := database.Pool.Exec(ctx, "create table filled_from (who text not null)"); err != nil {
				return err
			}
			return write("from")(ctx, database)
		}}
		copied := Filled{Key: filledKey(t), From: &from, Fill: write("copy")}
		for _, row := range []struct {
			filled Filled
			want   []string
		}{
			{copied, []string{"copy", "from"}},
			{from, []string{"from"}},
		} {
			clone := OpenFilled(t, row.filled)
			rows, err := clone.Pool.Query(context.Background(), "select who from filled_from order by who")
			if err != nil {
				t.Fatalf("read the rows of %q's clone: %v", row.filled.Key, err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the rows of %q's clone: %v", row.filled.Key, err)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the clone of %q holds the rows %q; want %q", row.filled.Key, got, row.want)
			}
		}
		if fills := fromFills.Load(); fills != 1 {
			t.Errorf("From's Fill ran %d times; want once", fills)
		}
	})
	t.Run("from a template that could not be made", func(t *testing.T) {
		t.Parallel()
		// Where no database is named this skips t on its own goroutine: fatalOf runs
		// OpenFilled on another, where a skip would not end the row.
		ready(t)
		fromFailure := errors.New("the Fill of From failed")
		var copyFills atomic.Int64
		from := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error { return fromFailure }}
		copied := Filled{Key: filledKey(t), From: &from, Fill: func(context.Context, *store.Store) error {
			copyFills.Add(1)
			return nil
		}}
		failure := fatalOf(t, func(t testing.TB) { OpenFilled(t, copied) })
		for _, want := range []string{fmt.Sprintf("prepare the template it copies, %q", from.Key), fromFailure.Error()} {
			if !strings.Contains(failure, want) {
				t.Errorf("OpenFilled of the copy failed with %q; want it to say %q", failure, want)
			}
		}
		if again := fatalOf(t, func(t testing.TB) { OpenFilled(t, copied) }); again != failure {
			t.Errorf("a second OpenFilled of the copy failed with %q; want the first one's error, %q", again, failure)
		}
		if fills := copyFills.Load(); fills != 0 {
			t.Errorf("the copy's Fill ran %d times; want none, since the template it copies could not be made", fills)
		}
	})
}

// RunEagerFrom makes its templates through makeEagerly before it calls run. Exercise that setup
// directly here: calling Run inside this package's own Main would drop the outer run's templates
// and close its admin pool. OpenFrom must clone the eager From without calling either migration
// again, and OpenFilled must clone the eager Filled without filling it again. makeEagerly resolves
// Open's template first and then makes the From beside the Filled's, so the row asserts no order
// between the From and the Filled.
func TestRunEagerFromMakesTheFromTemplateBeforeTheTests(t *testing.T) {
	ready(t)
	var migrations, fills int
	from := From{
		Key: filledKey(t),
		Migrate: func(databaseURL string) error {
			migrations++
			ctx := context.Background()
			connection, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				return err
			}
			defer connection.Close(ctx)
			_, err = connection.Exec(ctx, `create table eager_from (n integer not null); insert into eager_from values (42)`)
			return err
		},
	}
	filled := Filled{
		Key: filledKey(t),
		Fill: func(context.Context, *store.Store) error {
			fills++
			return nil
		},
	}
	raw, ok := eagerServer()
	if !ok {
		t.Fatal("the database is ready but the eager runner has no server")
	}
	makeEagerly(raw, []From{from}, []Filled{filled}, nil)
	if migrations != 1 || fills != 1 {
		t.Fatalf("before run: From migrated %d times and Filled filled %d times, want 1 each", migrations, fills)
	}
	for range 2 {
		clone := OpenFrom(t, from.Key, func(string) error {
			migrations++
			return errors.New("OpenFrom reran the migration instead of reusing its eager template")
		})
		var answer int
		if err := clone.Pool.QueryRow(t.Context(), `select n from eager_from`).Scan(&answer); err != nil {
			t.Fatalf("read the From's row on its clone: %v", err)
		}
		if answer != 42 {
			t.Errorf("the From's clone holds %d, want 42", answer)
		}
	}
	OpenFilled(t, filled)
	makeEagerly(raw, []From{from}, []Filled{filled}, nil)
	if migrations != 1 || fills != 1 {
		t.Errorf("after reuse: From migrated %d times and Filled filled %d times, want 1 each", migrations, fills)
	}
}

// Every test that asks OpenShared for a key reads one database, a copy of the key's template with
// what its migrate wrote, made once: two readers find the same database and the migrate ran once.
// That database takes a write to a table its readers may write and refuses one to any other table
// with SQLSTATE 42501, so a reader that writes the corpus fails on its own write and changes
// nothing the others read, while OpenFrom's clone of the same key is a database of its own that
// takes the write.
func TestTheSharedDatabaseIsOneCopyOfTheTemplateThatRefusesWrites(t *testing.T) {
	t.Parallel()
	key := filledKey(t)
	var migrations atomic.Int64
	migrate := func(databaseURL string) error {
		migrations.Add(1)
		ctx := context.Background()
		connection, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer connection.Close(ctx)
		_, err = connection.Exec(ctx, `create table shared_rows (who text not null); insert into shared_rows values ('migrate');
			create table shared_visits (id bigserial primary key, who text not null)`)
		return err
	}
	ctx := t.Context()
	names := make([]string, 0, 2)
	for range 2 {
		reader := OpenShared(t, key, migrate, "shared_visits")
		var name, who string
		if err := reader.Pool.QueryRow(ctx, `select current_database(), (select who from shared_rows)`).Scan(&name, &who); err != nil {
			t.Fatalf("read the shared database: %v", err)
		}
		if who != "migrate" {
			t.Errorf("the shared database holds %q; want the template's row, %q", who, "migrate")
		}
		names = append(names, name)
		_, err := reader.Pool.Exec(ctx, `insert into shared_rows values ('reader')`)
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "42501" {
			t.Errorf("a write to the shared database's corpus answered %v; want SQLSTATE 42501 (insufficient_privilege)", err)
		}
		if _, err := reader.Pool.Exec(ctx, `insert into shared_visits (who) values ('reader')`); err != nil {
			t.Errorf("a write to a table the readers may write: %v", err)
		}
	}
	if names[0] != names[1] {
		t.Errorf("two readers got the databases %q and %q; want one", names[0], names[1])
	}
	writer := OpenFrom(t, key, migrate)
	var name string
	if err := writer.Pool.QueryRow(ctx, `insert into shared_rows values ('writer') returning current_database()`).Scan(&name); err != nil {
		t.Fatalf("write to OpenFrom's clone of the key: %v", err)
	}
	if name == names[0] {
		t.Errorf("OpenFrom's clone is the shared database %q; want a database of its own", name)
	}
	if n := migrations.Load(); n != 1 {
		t.Errorf("the template's migrate ran %d times; want once", n)
	}
}
