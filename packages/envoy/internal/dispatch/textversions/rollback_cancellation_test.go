package textversions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestKeywordTransactionRollbackHonorsCallerCancellation ends the caller's context at the entry of
// the rollback of each keyword transaction a serving process's shutdown, or a restore run, waits
// on, before pgx sends it (storetest.StatementGate), with the transaction open and holding the
// fill's cursor row: a batch of the fill (filler.batch) and of the spec vector pass
// (filler.sweep), each on the raw lease pool a serving process writes it through and refused with
// duty.ErrHoldLost, and a batch of the restore (filler.restoreTx, through RestoreSpecVectors), on
// the shared pool, refused with *RestoreRefusedError. Each runs with the store's link frozen at
// the rollback (storetest.LinkedStore), as a database that stops answering, and with it carrying
// bytes, as a row of storetest.CancelAtRollback. A rollback on a context the caller cannot end
// waits at the freeze until the test ends, so the frozen row fails at the shared wait, and the
// carrying row fails on how the rollback ended: the database answers it, where the caller's
// cancellation must end it unsent.
func TestKeywordTransactionRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	holdLost := func(err error) bool { return errors.Is(err, duty.ErrHoldLost) }
	for _, site := range []struct {
		name string
		// start readies database for the transaction, which runs on through, the store whose
		// connections the link carries, and on caller, the context the row ends at its rollback.
		start func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction
	}{
		{name: "a batch of the fill", start: func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			call := func() error {
				_, err := fill.batch(caller, 0)
				return err
			}
			return storetest.CancelledTransaction{Call: call, Refused: holdLost, Pool: leases.Stat, Visible: cursorRowsOf(database)}
		}},
		{name: "a batch of the spec vector pass", start: func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			call := func() error {
				_, err := fill.sweepFrom(caller, sweepKey{})
				return err
			}
			return storetest.CancelledTransaction{Call: call, Refused: holdLost, Pool: leases.Stat, Visible: cursorRowsOf(database)}
		}},
		{name: "a batch of the restore", start: func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			// The restore locks the cursor row the test writes, so at its rollback its transaction
			// holds a transaction id. It is refused before it writes anything, so no read of what it
			// changed tells its rollback from none: the row's wait for its backend to end does.
			if _, err := database.Pool.Exec(t.Context(), createCursorQuery, nil, RulesVersion); err != nil {
				t.Fatalf("write the fill's cursor row: %v", err)
			}
			keys, err := auth.ParseSigningKeys(processestest.MainProcessSigningKey)
			if err != nil {
				t.Fatalf("parse signing key: %v", err)
			}
			head, err := processes.Register(t.Context(), database.Pool, processes.Instance{Commit: "head", SigningKeys: keys.Fingerprints()})
			if err != nil {
				t.Fatalf("register a process of this build: %v", err)
			}
			t.Cleanup(func() { _ = head.Deregister(context.Background()) })
			call := func() error {
				_, err := RestoreSpecVectors(caller, through)
				return err
			}
			refused := func(err error) bool {
				var refusal *RestoreRefusedError
				return errors.As(err, &refusal) && len(refusal.Processes) == 1 && refusal.Processes[0].ID == head.ID
			}
			return storetest.CancelledTransaction{Call: call, Refused: refused, Pool: through.Pool.Stat}
		}},
	} {
		storetest.LinkRows(t, site.name, func(t *testing.T, frozen bool) {
			storetest.CancelAtRollback(t, frozen, site.start)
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
