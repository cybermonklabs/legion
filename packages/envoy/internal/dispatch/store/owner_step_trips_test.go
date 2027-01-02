//go:build testhooks

package store_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnOwnerStepAddsNoRoundTrip runs each transaction twice on one connection, since the first run prepares its statements, and
// reads what the second one sent.
func TestAnOwnerStepAddsNoRoundTrip(t *testing.T) {
	t.Parallel()
	const first, second, own = `select $1::int`, `select $1::int + 1`, `select $1::int + 2`
	toOwner, back := store.OwnerSwitchesForTest[0], store.OwnerSwitchesForTest[1]
	// The recorder names a text once for each of its commands.
	ended := back + "; commit"
	database := store.OpenTestStore(t)
	sent := &storetest.SentStatements{}
	requests, err := store.OpenRequestPool(t.Context(), storetest.SentStore(t, database, sent).Pool, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requests.Close)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	read := func(ctx context.Context, tx pgx.Tx, sql string) error { return tx.QueryRow(ctx, sql, 1).Scan(new(int)) }
	asOwner := func(tx pgx.Tx, sql string) error {
		return store.AsOwner(ctx, tx, "a rule of this test", func(tx pgx.Tx) error { return read(ctx, tx, sql) })
	}
	for _, c := range []struct {
		name string
		work func(tx pgx.Tx) error
		want [][]string
	}{
		{"two owner steps, then a statement of the request", func(tx pgx.Tx) error {
			for _, sql := range []string{first, second} {
				if err := asOwner(tx, sql); err != nil {
					return err
				}
			}
			return read(ctx, tx, own)
		}, [][]string{{toOwner, first}, {second}, {back, own}, {"commit"}}},
		{"an owner step that ends the transaction", func(tx pgx.Tx) error { return asOwner(tx, first) },
			[][]string{{toOwner, first}, {ended, ended}}},
		{"an owner step that sends nothing", func(tx pgx.Tx) error {
			return store.AsOwner(ctx, tx, "a rule of this test", func(pgx.Tx) error { return nil })
		}, [][]string{{"commit"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got [][]string
			for range 2 {
				tx, err := requests.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				before := len(sent.RoundTrips())
				if err := c.work(tx); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				got = nil
				for _, trip := range sent.RoundTrips()[before:] {
					var texts []string
					for _, statement := range trip.Statements {
						texts = append(texts, statement.SQL)
					}
					got = append(got, texts)
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("it sent %q, want %q", got, c.want)
			}
		})
	}
}
