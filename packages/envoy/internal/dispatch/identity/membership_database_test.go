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
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain gives the package's Postgres-backed tests a database each (storetest.Main).
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// fixedDatabaseClock opens a pool whose unqualified now() and clock_timestamp() return a fixed
// instant. Its search path puts a schema of the test's own before pg_catalog, so the test can set
// a database time behind the process clock without letting confirmations age between statements.
func fixedDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Pool {
	t.Helper()
	ctx := testwait.Context(t)
	const schema = "fixed_clock"
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select timestamptz '%[2]s' $$;
		create function %[1]s.clock_timestamp() returns timestamptz language sql volatile as $$ select timestamptz '%[2]s' $$;
	`, schema, at.UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("fix the database's clock: %v", err)
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	}).Pool
}

// A confirmation's age comes from the database. With its clock fixed two hours behind the test's
// start, a confirmation a minute short of MembershipMaxAge still stands, for the minute it has
// left, and one a minute past that age lapses. A process clock would see both as lapsed.
func TestMembershipAgesAConfirmationByTheDatabasesClock(t *testing.T) {
	databaseNow := time.Now().Add(-2 * time.Hour)
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := fixedDatabaseClock(t, database, databaseNow)
	people := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil)
	if err := people.SignIn(ctx, memberEmail, "refresh-1", ""); err != nil {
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

	if stands, err := membership.Confirm(ctx, memberEmail); err != nil || stands != MembershipMaxAge || refreshes.Load() != 0 {
		t.Fatalf("Confirm right after the sign-in: stands %s, err=%v refreshes=%d, want %s, nil and none", stands, err, refreshes.Load(), MembershipMaxAge)
	}
	confirmedAgo(MembershipMaxAge - time.Minute)
	if stands, err := membership.Confirm(ctx, memberEmail); err != nil || stands != time.Minute || refreshes.Load() != 0 {
		t.Fatalf("Confirm of a confirmation the database dates %s old: stands %s, err=%v refreshes=%d, want a minute, nil and none", MembershipMaxAge-time.Minute, stands, err, refreshes.Load())
	}
	confirmedAgo(MembershipMaxAge + time.Minute)
	if _, err := membership.Confirm(ctx, memberEmail); !errors.Is(err, ErrSignInUnavailable) || refreshes.Load() != 1 {
		t.Fatalf("Confirm of a confirmation the database dates %s old: err=%v refreshes=%d, want ErrSignInUnavailable after one refresh", MembershipMaxAge+time.Minute, err, refreshes.Load())
	}
}
