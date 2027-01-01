package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TurnRowSecurityOn puts the requests of each later transaction under the row policies, whether or not what
// store.TurnRowSecurityOn asks for holds. A transaction of the test that is open meanwhile counts as older than the
// switch, and store.RequireRowSecurity refuses until it has ended. Where row security is on already, it keeps its times.
func TurnRowSecurityOn(t interface {
	Helper()
	Fatalf(format string, args ...any)
}, database *store.Store) {
	t.Helper()
	ctx := store.WithSystemWork(context.Background())
	for _, step := range []string{
		`update public.row_security_switch set turned_on_at = coalesce(turned_on_at, clock_timestamp())`,
		`update public.row_security_switch set seen_at = coalesce(seen_at, clock_timestamp())`,
	} {
		written, err := database.Pool.Exec(ctx, step)
		if err != nil {
			t.Fatalf("turn row security on: %v", err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("turn row security on: %d rows of row_security_switch, want its one", written.RowsAffected())
		}
	}
}

// WriteAccess commits write in a transaction of its own, with row security as it stands. Only a write that limits a person
// is refused while row security is off, as released, so WriteAccess then turns it on, as an operator does before the first
// of them, and writes again until the transactions from before the switch have ended: a server under test can have one open
// at any moment. A test that holds one open calls TurnRowSecurityOn before it begins it, or fails with the refusal, which
// names it.
func WriteAccess(t testing.TB, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, write)
	if errors.Is(err, store.ErrRowSecurityNotReady) {
		TurnRowSecurityOn(t, database)
		testwait.Until(t, "the transactions from before the switch to end, to "+what, func() (string, bool) {
			err = pgx.BeginFunc(ctx, database.Pool, write)
			if errors.Is(err, store.ErrRowSecurityNotReady) {
				return err.Error(), false
			}
			return "", true
		})
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}
