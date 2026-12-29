package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func fixedDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Pool {
	t.Helper()
	ctx := testwait.Context(t)
	const schema = "fixed_clock"
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select timestamptz '%[2]s' $$;
	`, schema, at.UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("fix the database's clock: %v", err)
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	}).Pool
}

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
		People: people,
		Rule:   GroupRule{Group: memberGroup},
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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestARefusedRefreshEndsOnlyTheSignInItJudged(t *testing.T) {
	for _, row := range []struct {
		name          string
		rule          SignInRule
		judged, newer string
		refused       error
	}{
		{"a group, the same account", GroupRule{Group: memberGroup}, "", "", nil},
		{"a domain, the same account", DomainRule{Domain: memberDomain}, "google-subject", "google-subject", nil},
		{"a domain, another account", DomainRule{Domain: memberDomain}, "google-subject", "google-subject-B", ErrSignInReplaced},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
			sessions := peoplestore.NewPgSessionStore(database.Pool)
			cache := NewCache(clocktest.New(cacheStart))
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			signIn := func(subject, refreshToken string) (cookie *http.Request, generation int64) {
				t.Helper()
				if err := row.rule.WriteSignIn(ctx, people, memberEmail, subject, refreshToken, ""); err != nil {
					t.Fatalf("sign in with %s: %v", refreshToken, err)
				}
				generation, err := sessions.EnsureSession(ctx, memberEmail)
				if err != nil {
					t.Fatalf("the session of the sign-in with %s: %v", refreshToken, err)
				}
				return cookieRequest(t, memberEmail, generation), generation
			}
			lapse := func() {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, memberEmail); err != nil {
					t.Fatalf("date the confirmation two hours back: %v", err)
				}
			}
			stored := func() (membership auth.PersonMembership, generation int64) {
				t.Helper()
				membership, _, err := people.Membership(ctx, memberEmail)
				if err != nil {
					t.Fatal(err)
				}
				if generation, _, err = sessions.CurrentSessionGeneration(ctx, memberEmail); err != nil {
					t.Fatal(err)
				}
				return membership, generation
			}
			var refused []string
			whileTheIssuerAnswers := func() {}
			membership := &Membership{People: people, Rule: row.rule, Cache: cache,
				SignIn: refresherFunc(func(_ context.Context, refreshToken string) (oidc.Session, error) {
					refused = append(refused, refreshToken)
					whileTheIssuerAnswers()
					return oidc.Session{}, fmt.Errorf(`oidc: refresh: %w: oauth2: "invalid_grant"`, oidc.ErrGrantRefused)
				})}
			login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership, Cache: cache}
			keepsNoEntry := func() {
				t.Helper()
				if _, held := cache.Session(memberEmail); held {
					t.Fatal("the process still holds the entry it kept before the issuer refused the refresh")
				}
			}

			older, _ := signIn(row.judged, "refresh-1")
			if _, err := login.Login(older); err != nil {
				t.Fatalf("the first sign-in's cookie: %v", err)
			}
			lapse()
			var newer *http.Request
			var generation int64
			whileTheIssuerAnswers = func() { newer, generation = signIn(row.newer, "refresh-2") }
			if _, err := membership.Confirm(ctx, memberEmail); !errors.Is(err, row.refused) {
				t.Fatalf("Confirm of a refresh token refused after a newer sign-in: err = %v, want %v", err, row.refused)
			}
			if got, now := stored(); got.RefreshToken != "refresh-2" || !membership.fresh(got) || got.Subject != row.newer || now != generation {
				t.Fatalf("the refusal of refresh-1 left %#v at session generation %d, want the newer sign-in's refresh-2, its confirmation and generation %d", got, now, generation)
			}
			keepsNoEntry()
			if out := logged.String(); strings.Contains(out, "sign-in ended") || !strings.Contains(out, "level=INFO") || !strings.Contains(out, "a newer sign-in") {
				t.Errorf("the refusal that ended nothing logged:\n%s", out)
			}
			if _, err := login.Login(newer); err != nil {
				t.Fatalf("the newer sign-in's cookie: %v", err)
			}

			lapse()
			whileTheIssuerAnswers = func() {}
			if _, err := membership.Confirm(ctx, memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm of a refused refresh token that still stands: err = %v, want ErrNoIdentity", err)
			}
			if got, now := stored(); got.RefreshToken != "" || got.Confirmed || now != generation+1 {
				t.Fatalf("the refusal of refresh-2 left %#v at session generation %d, want no refresh token, no confirmation and generation %d", got, now, generation+1)
			}
			keepsNoEntry()
			if out := logged.String(); !strings.Contains(out, "sign-in ended") {
				t.Errorf("the refusal that ended the sign-in logged:\n%s", out)
			}
			if _, err := login.Login(newer); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("the ended sign-in's cookie: err = %v, want ErrNoIdentity", err)
			}
			if !slices.Equal(refused, []string{"refresh-1", "refresh-2"}) {
				t.Fatalf("the issuer was asked to refresh %q, want refresh-1 and then refresh-2", refused)
			}
		})
	}
}

// What replaced the sign-in a refresh began with stands, whatever the issuer answers for it: the
// late confirmation writes nothing, and the person is admitted only on a confirmation the same
// account holds now, for what is left of its hour.
func TestALateConfirmationKeepsWhatReplacedTheSignInItJudged(t *testing.T) {
	t.Parallel()
	group, domain := GroupRule{Group: memberGroup}, DomainRule{Domain: memberDomain}
	const account = "google-subject"
	groupClaims := oidc.Claims{Username: "ExampleIdP_" + memberEmail, Providers: []string{"ExampleIdP"}, Groups: []string{memberGroup}}
	domainClaims := oidc.Claims{Subject: account, Email: memberEmail, EmailVerified: true, HostedDomain: memberDomain}
	const (
		nothing = iota
		newerSignIn
		otherAccount
		otherProcess
		signOut
	)
	for _, row := range []struct {
		name      string
		rule      SignInRule
		subject   string
		claims    oidc.Claims
		meanwhile int
		refused   error
		token     string
	}{
		{"a group, nothing", group, "", groupClaims, nothing, nil, "refresh-late"},
		{"a group, a newer sign-in", group, "", groupClaims, newerSignIn, nil, "refresh-2"},
		{"a group, another process's confirmation", group, "", groupClaims, otherProcess, nil, "refresh-2"},
		{"a group, a sign-out", group, "", groupClaims, signOut, ErrSignInReplaced, ""},
		{"a domain, nothing", domain, account, domainClaims, nothing, nil, "refresh-late"},
		{"a domain, a newer sign-in", domain, account, domainClaims, newerSignIn, nil, "refresh-2"},
		{"a domain, another process's confirmation", domain, account, domainClaims, otherProcess, nil, "refresh-2"},
		{"a domain, a sign-out", domain, account, domainClaims, signOut, ErrSignInReplaced, ""},
		{"a domain, another account's sign-in", domain, account, domainClaims, otherAccount, ErrSignInReplaced, "refresh-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
			sessions := peoplestore.NewPgSessionStore(database.Pool)
			signIn := func(subject, refreshToken string) error {
				return row.rule.WriteSignIn(ctx, people, memberEmail, subject, refreshToken, "")
			}
			age := func(interval string) error {
				_, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - $2::interval where email = $1`, memberEmail, interval)
				return err
			}
			if err := errors.Join(signIn(row.subject, "refresh-1"), age("2 hours")); err != nil {
				t.Fatal(err)
			}
			judged, _, err := people.Membership(ctx, memberEmail)
			if err != nil {
				t.Fatal(err)
			}
			generation, err := sessions.EnsureSession(ctx, memberEmail)
			if err != nil {
				t.Fatal(err)
			}
			meanwhile := func() error {
				switch row.meanwhile {
				case newerSignIn:
					return errors.Join(signIn(row.subject, "refresh-2"), age("30 minutes"))
				case otherAccount:
					return signIn(account+"-B", "refresh-2")
				case otherProcess:
					confirmed, err := people.ConfirmJudged(ctx, memberEmail, judged, "refresh-2")
					if err == nil && !confirmed {
						err = errors.New("the other process confirmed nothing")
					}
					return errors.Join(err, age("30 minutes"))
				case signOut:
					return errors.Join(sessions.RevokeSessions(ctx, memberEmail), people.End(ctx, memberEmail))
				}
				return nil
			}
			cache := NewCache(clocktest.New(cacheStart))
			membership := &Membership{People: people, Rule: row.rule, Cache: cache,
				SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
					return oidc.Session{Claims: row.claims, RefreshToken: "refresh-late"}, meanwhile()
				})}
			if row.refused != nil {
				login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership, Cache: cache}
				if _, err := login.Login(cookieRequest(t, memberEmail, generation)); !errors.Is(err, row.refused) {
					t.Errorf("the cookie's request: err = %v, want %v", err, row.refused)
				}
				if _, held := cache.Session(memberEmail); held {
					t.Error("the process keeps an entry for the sign-in that no longer stands")
				}
			} else {
				longest := MembershipMaxAge
				if row.meanwhile != nothing {
					longest = MembershipMaxAge / 2
				}
				if stands, err := membership.Confirm(ctx, memberEmail); err != nil || stands <= 0 || stands > longest {
					t.Errorf("Confirm: stands %s, err = %v, want nil and at most %s, what is left of the confirmation the row holds", stands, err, longest)
				}
			}
			got, _, err := people.Membership(ctx, memberEmail)
			if err != nil || got.RefreshToken != row.token || got.Confirmed != (row.token != "") {
				t.Errorf("the row holds %#v (%v), want the refresh token %q", got, err, row.token)
			}
		})
	}
}
