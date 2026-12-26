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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	fixedClockSchema     = "fixed_clock"
	fixedClockSearchPath = fixedClockSchema + ", public, pg_catalog"
)

func fixDatabaseClock(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select timestamptz '%[2]s' $$;
	`, fixedClockSchema, at.UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("fix the database's clock: %v", err)
	}
}

func fixedDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Pool {
	t.Helper()
	fixDatabaseClock(t, database, at)
	return onFixedClock(t, database)
}

func onFixedClock(t *testing.T, database *store.Store) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = fixedClockSearchPath
	}).Pool
}

func TestMembershipAgesAConfirmationByTheDatabasesClock(t *testing.T) {
	databaseNow := time.Now().Add(-2 * time.Hour)
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := fixedDatabaseClock(t, database, databaseNow)
	people := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(pool)
	if _, err := sessions.EnsureSession(ctx, memberEmail); err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if err := people.SignIn(ctx, memberEmail, "refresh-1", ""); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	var refreshes atomic.Int32
	membership := &Membership{
		People:   people,
		Sessions: sessions,
		Rule:     GroupRule{Group: memberGroup},
		Cache:    NewCache(clocktest.New(time.Now())),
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

func TestCookieIdentityUsesSessionAndMembershipRows(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	fixDatabaseClock(t, database, time.Now().Add(-2*time.Hour))
	statements := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, statements, map[string]string{"search_path": fixedClockSearchPath})
	people := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(pool)
	var refreshes atomic.Int32
	fake := clocktest.New(time.Now())
	cache := NewCache(fake)
	login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache, Membership: &Membership{
		People: people, Sessions: sessions, Rule: GroupRule{Group: memberGroup}, Cache: cache,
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
		name       string
		arrange    func(t *testing.T, email string)
		generation int64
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
		}, 0, nil, 2, 0},
		{"a session of another generation", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, 2*time.Hour)
			session(t, email, 1)
		}, 0, ErrNoIdentity, 1, 0},
		{"a missing person", func(t *testing.T, email string) {
			session(t, email, 0)
		}, 0, ErrNoIdentity, 3, 0},
		{"a person who never signed in through the issuer", func(t *testing.T, email string) {
			if err := people.Record(ctx, email); err != nil {
				t.Fatalf("record %s: %v", email, err)
			}
			session(t, email, 0)
		}, 0, ErrNoIdentity, 3, 0},
		{"a fresh membership", func(t *testing.T, email string) {
			signIn(t, email)
			session(t, email, 2)
		}, 2, nil, 2, 0},
		{"a refresh token sealed under another signing key", func(t *testing.T, email string) {
			if err := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey("rotated-signing-key"), nil).SignIn(ctx, email, "refresh-"+email, ""); err != nil {
				t.Fatalf("sign %s in under another key: %v", email, err)
			}
			session(t, email, 0)
		}, 0, ErrNoIdentity, 3, 0},
		{"a confirmation a microsecond short of the hour", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, MembershipMaxAge-time.Microsecond)
			session(t, email, 0)
		}, 0, nil, 2, 0},
		{"a confirmation exactly an hour old", func(t *testing.T, email string) {
			signIn(t, email)
			confirmedAgo(t, email, MembershipMaxAge)
			session(t, email, 0)
		}, 0, ErrSignInUnavailable, 3, 1},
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
			if row.want == nil {
				sent := len(statements.Statements())
				if got, err := login.Login(cookieRequest(t, email, row.generation)); err != nil || got != email {
					t.Fatalf("the warm cookie names %q, %v, want %s", got, err, email)
				}
				if ran := statements.Statements()[sent:]; len(ran) != 0 {
					t.Fatalf("the warm cookie sent statements: %q, want none", ran)
				}
			}
		})
	}

	t.Run("a real confirmation shortens the cache entry", func(t *testing.T) {
		const email = "confirmation-bound@d.example"
		signIn(t, email)
		session(t, email, 0)
		confirmedAgo(t, email, MembershipMaxAge-time.Second)
		if got, err := login.Login(cookieRequest(t, email, 0)); err != nil || got != email {
			t.Fatalf("one second before the confirmation ends: %q, %v, want %s", got, err, email)
		}
		confirmedAgo(t, email, MembershipMaxAge)
		fake.Advance(time.Second - time.Nanosecond)
		sent := len(statements.Statements())
		if got, err := login.Login(cookieRequest(t, email, 0)); err != nil || got != email {
			t.Fatalf("just before the confirmation's remaining second ends: %q, %v, want %s", got, err, email)
		}
		if ran := statements.Statements()[sent:]; len(ran) != 0 {
			t.Fatalf("the warm cookie sent statements: %q, want none", ran)
		}
		fake.Advance(time.Nanosecond)
		sent, refreshed := len(statements.Statements()), refreshes.Load()
		if got, err := login.Login(cookieRequest(t, email, 0)); got != "" || !errors.Is(err, ErrSignInUnavailable) {
			t.Fatalf("at the confirmation's expiry, before the five-second cache limit: %q, %v, want ErrSignInUnavailable", got, err)
		}
		if ran := statements.Statements()[sent:]; len(ran) != 3 || refreshes.Load()-refreshed != 1 {
			t.Fatalf("the expired confirmation sent %q and asked the issuer %d times, want generation plus two membership reads and one refresh", ran, refreshes.Load()-refreshed)
		}
	})

	t.Run("an expired cache entry rechecks a lapsed real confirmation", func(t *testing.T) {
		const email = "expired@d.example"
		signIn(t, email)
		session(t, email, 0)
		if got, err := login.Login(cookieRequest(t, email, 0)); err != nil || got != email {
			t.Fatalf("the fresh sign-in names %q, %v, want %s", got, err, email)
		}
		confirmedAgo(t, email, MembershipMaxAge)
		fake.Advance(IdentityCacheTTL - time.Nanosecond)
		sent := len(statements.Statements())
		if got, err := login.Login(cookieRequest(t, email, 0)); err != nil || got != email {
			t.Fatalf("just before the entry ends: %q, %v, want %s", got, err, email)
		}
		if ran := statements.Statements()[sent:]; len(ran) != 0 {
			t.Fatalf("the warm cookie sent statements: %q, want none", ran)
		}
		fake.Advance(time.Nanosecond)
		for range 2 {
			sent, refreshed := len(statements.Statements()), refreshes.Load()
			if got, err := login.Login(cookieRequest(t, email, 0)); got != "" || !errors.Is(err, ErrSignInUnavailable) {
				t.Fatalf("after the entry ends: %q, %v, want ErrSignInUnavailable", got, err)
			}
			if ran := statements.Statements()[sent:]; len(ran) != 3 || refreshes.Load()-refreshed != 1 {
				t.Fatalf("a refused refresh sent %q and asked the issuer %d times, want generation plus two membership reads and one refresh", ran, refreshes.Load()-refreshed)
			}
		}
	})

	t.Run("another replica's revocation", func(t *testing.T) {
		const email = "replicated@d.example"
		signIn(t, email)
		session(t, email, 0)
		endingClock, servingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
		replica := func(c *clocktest.Fake, refresh func() (oidc.Session, error)) CookieIdentity {
			pool := onFixedClock(t, database)
			people, sessions := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil), peoplestore.NewPgSessionStore(pool)
			cache := NewCache(c)
			return CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache, Membership: &Membership{
				People: people, Sessions: sessions, Rule: GroupRule{Group: memberGroup}, Cache: cache,
				SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) { return refresh() }),
			}}
		}
		ending := replica(endingClock, func() (oidc.Session, error) {
			return oidc.Session{}, fmt.Errorf(`oidc: refresh: %w: oauth2: "invalid_grant"`, oidc.ErrGrantRefused)
		})
		var asked atomic.Int32
		serving := replica(servingClock, func() (oidc.Session, error) {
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
		if got, err := serving.Login(cookieRequest(t, email, 0)); err != nil || got != email || asked.Load() != 0 {
			t.Fatalf("the other process's still-warm cookie: %q, %v after %d refreshes, want %s without refreshing", got, err, asked.Load(), email)
		}
		servingClock.Advance(IdentityCacheTTL)
		if got, err := serving.Login(cookieRequest(t, email, 0)); !errors.Is(err, ErrNoIdentity) || asked.Load() != 0 {
			t.Fatalf("the serving replica reads the cookie the other replica ended as %q, %v after asking the issuer %d times; want ErrNoIdentity without asking", got, err, asked.Load())
		}
		if got, want := state(t, email), fmt.Sprintf("session at 1 (found true), membership %+v (found true)", auth.PersonMembership{}); got != want {
			t.Fatalf("after the other replica ended the sign-in: %s, want %s", got, want)
		}
	})
}
