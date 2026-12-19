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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
