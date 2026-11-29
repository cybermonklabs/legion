package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain gives the package's Postgres-backed tests a database each (storetest.Main).
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// laggingDatabaseClock opens a pool whose unqualified now() returns a fixed instant. Its search
// path puts a schema of the test's own before pg_catalog, so the test can set a database time
// behind the process clock without letting confirmations age between statements.
func laggingDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Pool {
	t.Helper()
	ctx := testwait.Context(t)
	const schema = "lagging_clock"
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select timestamptz '%[2]s' $$;
	`, schema, at.UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("make the database's clock lag: %v", err)
	}
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool on the lagging clock: %v", err)
	}
	pool := store.NewPool(opened)
	t.Cleanup(func() { testwait.Returns(t, "the lagging-clock pool to close", pool.Close) })
	return pool
}

// A confirmation's age comes from the database. With its clock fixed two hours behind the test's
// start, a confirmation a minute short of MembershipMaxAge still stands, and one a minute past
// that age lapses. A process clock would see both as lapsed.
func TestMembershipAgesAConfirmationByTheDatabasesClock(t *testing.T) {
	databaseNow := time.Now().Add(-2 * time.Hour)
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := laggingDatabaseClock(t, database, databaseNow)
	people := store.NewPgPeopleStore(pool, testSigningKey, nil)
	if err := people.SignIn(ctx, memberEmail, "refresh-1"); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	var refreshes atomic.Int32
	membership := &Membership{
		People:   people,
		Sessions: &testSessionStore{generations: map[string]int64{memberEmail: 0}},
		Rule:     GroupRule{Group: memberGroup},
		SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
			refreshes.Add(1)
			return oidc.Session{}, fmt.Errorf("oidc: refresh: %w: the test answers none", oidc.ErrIssuerUnavailable)
		}),
	}
	confirmedAgo := func(age time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, memberEmail, age.Seconds()); err != nil {
			t.Fatalf("date the confirmation %s back: %v", age, err)
		}
	}

	if err := membership.Confirm(ctx, memberEmail); err != nil || refreshes.Load() != 0 {
		t.Fatalf("Confirm right after the sign-in: err=%v refreshes=%d, want nil and none", err, refreshes.Load())
	}
	confirmedAgo(MembershipMaxAge - time.Minute)
	if err := membership.Confirm(ctx, memberEmail); err != nil || refreshes.Load() != 0 {
		t.Fatalf("Confirm of a confirmation the database dates %s old: err=%v refreshes=%d, want nil and none", MembershipMaxAge-time.Minute, err, refreshes.Load())
	}
	confirmedAgo(MembershipMaxAge + time.Minute)
	if err := membership.Confirm(ctx, memberEmail); !errors.Is(err, ErrSignInUnavailable) || refreshes.Load() != 1 {
		t.Fatalf("Confirm of a confirmation the database dates %s old: err=%v refreshes=%d, want ErrSignInUnavailable after one refresh", MembershipMaxAge+time.Minute, err, refreshes.Load())
	}
}
