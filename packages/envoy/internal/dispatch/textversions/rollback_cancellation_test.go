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

func TestKeywordTransactionRollbackHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	holdLost := func(err error) bool { return errors.Is(err, duty.ErrHoldLost) }
	onLeases := func(call func(fill *filler, caller context.Context) error) func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
		return func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			leases := storetest.RawLeases(t, through.Pool)
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			fill.pool, fill.holder = leases, uuid.New()
			return storetest.CancelledTransaction{Call: func() error { return call(fill, caller) }, Refused: holdLost, Pool: leases.Stat, Visible: cursorRowsOf(database)}
		}
	}
	for _, site := range []struct {
		name  string
		start func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction
	}{
		{name: "a batch of the fill", start: onLeases(func(fill *filler, caller context.Context) error {
			_, err := fill.batch(caller, 0)
			return err
		})},
		{name: "a batch of the spec vector pass", start: onLeases(func(fill *filler, caller context.Context) error {
			_, err := fill.sweepFrom(caller, sweepKey{})
			return err
		})},
		{name: "a batch of the restore", start: func(t *testing.T, database, through *store.Store, caller context.Context) storetest.CancelledTransaction {
			if _, err := database.Pool.Exec(t.Context(), createCursorQuery, nil, RulesVersion); err != nil {
				t.Fatalf("write the fill's cursor row: %v", err)
			}
			keys, err := auth.ParseSigningKeys(processestest.MainProcessSigningKey)
			if err != nil {
				t.Fatalf("parse signing key: %v", err)
			}
			head, err := processes.Register(t.Context(), database.Pool, processes.Instance{Commit: "head", SigningKeys: keys.Fingerprints()}, nil)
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
		t.Run(site.name, func(t *testing.T) {
			t.Parallel()
			storetest.LinkRows(t, func(t *testing.T, frozen bool) {
				t.Parallel()
				storetest.CancelAtRollback(t, frozen, site.start)
			})
		})
	}
}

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
