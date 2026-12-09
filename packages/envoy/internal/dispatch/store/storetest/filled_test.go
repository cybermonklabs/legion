package storetest

import (
	"context"
	"errors"
	"fmt"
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
	makeEagerly(raw, []From{from}, []Filled{filled})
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
	makeEagerly(raw, []From{from}, []Filled{filled})
	if migrations != 1 || fills != 1 {
		t.Errorf("after reuse: From migrated %d times and Filled filled %d times, want 1 each", migrations, fills)
	}
}
