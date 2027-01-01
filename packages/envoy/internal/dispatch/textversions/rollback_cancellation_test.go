package textversions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestKeywordTransactionRollbackHonorsCallerCancellation ends the caller's context at the entry of
// the rollback of each keyword transaction a serving process's shutdown waits on, before pgx sends
// it (storetest.StatementGate), with the transaction open and holding the fill's cursor row: a
// batch of the fill (filler.batch) and of the spec vector pass (filler.sweep), each on the raw
// lease pool a serving process writes it through and refused with duty.ErrHoldLost. Each runs with
// the store's link frozen at the rollback (storetest.LinkedStore), as a database that stops
// answering, and with it carrying bytes, as a row of storetest.CancelAtRollback.
func TestKeywordTransactionRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	holdLost := func(err error) bool { return errors.Is(err, duty.ErrHoldLost) }
	// onLeases starts a transaction of the fill that call runs on fill and the caller's context.
	// fill writes through the raw lease pool, as a serving process's fill does, under a holder
	// duty_holds does not name, so its hold check refuses the transaction.
	onLeases := func(call func(fill *filler, caller context.Context) error) func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
		return func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			return storetest.CancelledTransaction{Call: func() error { return call(fill, caller) }, Refused: holdLost, Pool: storetest.OpenedLeases(t, storetest.Leases(t, through.Pool)).Stat, Visible: cursorRowsOf(database)}
		}
	}
	for _, site := range []struct {
		name  string
		start func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction
	}{
		{name: "a batch of the fill", start: onLeases(func(fill *filler, caller context.Context) error {
			_, err := fill.batch(caller, 0, "")
			return err
		})},
		{name: "a batch of the spec vector pass", start: onLeases(func(fill *filler, caller context.Context) error {
			_, err := fill.sweepFrom(caller, sweepKey{})
			return err
		})},
	} {
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			storetest.LinkRows(t, func(t *testing.T, frozen bool) {
				t.Parallel()
				storetest.CancelAtRollback(t, frozen, site.start)
			})
		})
	}
}

// cursorRowsOf says how many cursor rows of the fill a reader of database sees, "" for none: the
// row a batch creates where none is (lockCursor).
func cursorRowsOf(database *store.Store) func(*testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions_fill`).Scan(&rows); err != nil {
			t.Fatalf("count the fill's cursor rows: %v", err)
		}
		if rows == 0 {
			return ""
		}
		return fmt.Sprintf("%d cursor rows of the fill", rows)
	}
}
