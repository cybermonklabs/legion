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

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain gives the package's Postgres-backed tests a database each (storetest.Main).
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	fixedClockSchema = "fixed_clock"
	// fixedClockSearchPath puts the test's own schema before pg_catalog, so a pool on it reads the
	// now() fixDatabaseClock creates in place of the database's.
	fixedClockSearchPath = fixedClockSchema + ", public, pg_catalog"
)

// fixDatabaseClock creates in database a now() that returns at, which every pool whose search path
// is fixedClockSearchPath reads, so the test can set a database time behind the process clock
// without letting confirmations age between statements.
func fixDatabaseClock(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select timestamptz '%[2]s' $$;
	`, fixedClockSchema, at.UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("fix the database's clock: %v", err)
	}
}

// fixedDatabaseClock fixes database's clock at at (fixDatabaseClock) and opens a pool that reads it.
func fixedDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Pool {
	t.Helper()
	fixDatabaseClock(t, database, at)
	return onFixedClock(t, database)
}

// onFixedClock opens a pool of its own on database that reads the clock fixDatabaseClock fixed, as
// another Dispatch process on the same database does.
func onFixedClock(t *testing.T, database *store.Store) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = fixedClockSearchPath
	}).Pool
}

// A confirmation's age comes from the database. With its clock fixed two hours behind the test's
// start, a confirmation a minute short of MembershipMaxAge still stands, and one a minute past
// that age lapses. A process clock would see both as lapsed.
func TestMembershipAgesAConfirmationByTheDatabasesClock(t *testing.T) {
	databaseNow := time.Now().Add(-2 * time.Hour)
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := fixedDatabaseClock(t, database, databaseNow)
	people := store.NewPgPeopleStore(pool, testSigningKey, nil)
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

// Login judges a cookie on real rows by one read of its session with its person's membership
// (store.PgPeopleStore.SessionMembership), and sends nothing more where the confirmation stands. A
// session that is missing, or of another generation, is refused before any membership fact is used,
// so even a lapsed confirmation is not refreshed; a session at generation zero is a session. A
// missing person, one who never signed in through the issuer, and one whose refresh token does not
// open are refused once the refresh has read the membership again under its flight, without asking
// the issuer. The database's clock decides the hour: a confirmation a microsecond short of it stands,
// and one exactly an hour old is refreshed. No row writes anything. Another replica, with stores,
// pool and Membership of its own, that ends the sign-in refuses the cookie on this one at its next
// request, with no clock moved.
func TestCookieIdentityUsesLiveSessionMembershipFacts(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	fixDatabaseClock(t, database, time.Now().Add(-2*time.Hour))
	statements := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, statements, map[string]string{"search_path": fixedClockSearchPath})
	people := store.NewPgPeopleStore(pool, testSigningKey, nil)
	sessions := store.NewPgSessionStore(pool)
	var refreshes atomic.Int32
	login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Reader: people, Membership: &Membership{
		People: people, Sessions: sessions, Rule: GroupRule{Group: memberGroup},
		SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
			refreshes.Add(1)
			return oidc.Session{}, fmt.Errorf("oidc: refresh: %w: the test answers none", oidc.ErrIssuerUnavailable)
		}),
	}}
	signIn := func(t *testing.T, email string) {
		t.Helper()
		if err := people.SignIn(ctx, email, "refresh-"+email, ""); err != nil {
			t.Fatalf("sign %s in: %v", email, err)
		}
	}
	session := func(t *testing.T, email string, generation int64) {
		t.Helper()
		if _, err := sessions.EnsureSession(ctx, email); err != nil {
			t.Fatalf("establish the session of %s: %v", email, err)
		}
		for range generation {
			if err := sessions.RevokeSessions(ctx, email); err != nil {
				t.Fatalf("revoke the sessions of %s: %v", email, err)
			}
		}
	}
	confirmedAgo := func(t *testing.T, email string, age time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
			t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
		}
	}
	state := func(t *testing.T, email string) string {
		t.Helper()
		generation, sessionFound, err := sessions.CurrentSessionGeneration(ctx, email)
		if err != nil {
			t.Fatalf("read the session of %s: %v", email, err)
		}
		membership, personFound, err := people.Membership(ctx, email)
		if err != nil {
			t.Fatalf("read the membership of %s: %v", email, err)
		}
		return fmt.Sprintf("session at %d (found %t), membership %+v (found %t)", generation, sessionFound, membership, personFound)
	}

	for index, row := range []struct {
		name string
		// arrange writes the rows of email, the row's own person.
		arrange    func(t *testing.T, email string)
		generation int64
		// want is Login's error, nil where it names the person.
		want       error
		statements int
		refreshes  int32
	}{
		{"a missing session", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, 2*time.Hour)
		}, 0, ErrNoIdentity, 1, 0},
		{"a session at generation zero", func(t *testing.T, email string) {
			signIn(t, email)
			session(t, email, 0)
		}, 0, nil, 1, 0},
		{"a session of another generation", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, 2*time.Hour)
			session(t, email, 1)
		}, 0, ErrNoIdentity, 1, 0},
		{"a missing person", func(t *testing.T, email string) {
			session(t, email, 0)
		}, 0, ErrNoIdentity, 2, 0},
		{"a person who never signed in through the issuer", func(t *testing.T, email string) {
			if err := people.Record(ctx, email); err != nil {
				t.Fatalf("record %s: %v", email, err)
			}
			session(t, email, 0)
		}, 0, ErrNoIdentity, 2, 0},
		{"a fresh membership", func(t *testing.T, email string) {
			signIn(t, email)
			session(t, email, 2)
		}, 2, nil, 1, 0},
		{"a refresh token sealed under another signing key", func(t *testing.T, email string) {
			if err := store.NewPgPeopleStore(pool, auth.SingleSigningKey("rotated-signing-key"), nil).SignIn(ctx, email, "refresh-"+email, ""); err != nil {
				t.Fatalf("sign %s in under another key: %v", email, err)
			}
			session(t, email, 0)
		}, 0, ErrNoIdentity, 2, 0},
		{"a confirmation a microsecond short of the hour", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, MembershipMaxAge-time.Microsecond)
			session(t, email, 0)
		}, 0, nil, 1, 0},
		{"a confirmation exactly an hour old", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, MembershipMaxAge)
			session(t, email, 0)
		}, 0, ErrSignInUnavailable, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			email := fmt.Sprintf("person-%d@d.example", index)
			row.arrange(t, email)
			before := state(t, email)
			sent, refreshed := len(statements.Statements()), refreshes.Load()
			got, err := login.Login(cookieRequest(t, email, row.generation))
			ran := statements.Statements()[sent:]
			switch {
			case row.want == nil && (err != nil || got != email):
				t.Errorf("Login = %q, %v; want %s", got, err, email)
			case row.want != nil && (!errors.Is(err, row.want) || got != ""):
				t.Errorf("Login = %q, %v; want %v", got, err, row.want)
			}
			if len(ran) != row.statements {
				t.Errorf("Login sent %d statements, want %d: %q", len(ran), row.statements, ran)
			}
			if asked := refreshes.Load() - refreshed; asked != row.refreshes {
				t.Errorf("Login asked the issuer to refresh %d times, want %d", asked, row.refreshes)
			}
			if after := state(t, email); after != before {
				t.Errorf("Login changed the rows: %s before, %s after", before, after)
			}
		})
	}

	t.Run("another replica's revocation", func(t *testing.T) {
		const email = "replicated@d.example"
		signIn(t, email)
		session(t, email, 0)
		replica := func(refresh func() (oidc.Session, error)) CookieIdentity {
			pool := onFixedClock(t, database)
			people, sessions := store.NewPgPeopleStore(pool, testSigningKey, nil), store.NewPgSessionStore(pool)
			return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Reader: people, Membership: &Membership{
				People: people, Sessions: sessions, Rule: GroupRule{Group: memberGroup},
				SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) { return refresh() }),
			}}
		}
		ending := replica(func() (oidc.Session, error) {
			return oidc.Session{}, fmt.Errorf(`oidc: refresh: %w: oauth2: "invalid_grant"`, oidc.ErrGrantRefused)
		})
		var asked atomic.Int32
		serving := replica(func() (oidc.Session, error) {
			asked.Add(1)
			return oidc.Session{}, errors.New("the serving replica asked the issuer")
		})
		if got, err := serving.Login(cookieRequest(t, email, 0)); err != nil || got != email {
			t.Fatalf("the serving replica reads the cookie of a fresh sign-in as %q, %v; want %s", got, err, email)
		}
		confirmedAgo(t, email, 2*time.Hour)
		if _, err := ending.Login(cookieRequest(t, email, 0)); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("the other replica's Login once the issuer refuses the refresh token: %v, want ErrNoIdentity", err)
		}
		if got, err := serving.Login(cookieRequest(t, email, 0)); !errors.Is(err, ErrNoIdentity) || asked.Load() != 0 {
			t.Fatalf("the serving replica reads the cookie the other replica ended as %q, %v after asking the issuer %d times; want ErrNoIdentity without asking", got, err, asked.Load())
		}
		if got, want := state(t, email), fmt.Sprintf("session at 1 (found true), membership %+v (found true)", auth.PersonMembership{}); got != want {
			t.Fatalf("after the other replica ended the sign-in: %s, want %s", got, want)
		}
	})
}
