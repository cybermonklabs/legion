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

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
