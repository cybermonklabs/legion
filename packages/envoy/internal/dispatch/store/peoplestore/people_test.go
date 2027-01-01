package peoplestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPgPeopleStoreRecordsLastRequestAtMostHourly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	ctx := t.Context()
	const login = "request-activity@example.test"
	for _, age := range []time.Duration{0, 15 * time.Minute, 2 * time.Hour} {
		var old time.Time
		var oldLock string
		if age != 0 {
			if err := database.Pool.QueryRow(ctx, `update people set last_request_at = now() - $2::bigint * interval '1 second' where email = $1 returning last_request_at, xmax::text`, login, int64(age/time.Second)).Scan(&old, &oldLock); err != nil {
				t.Fatal(err)
			}
		}
		if err := people.Record(ctx, login); err != nil {
			t.Fatal(err)
		}
		var got *time.Time
		var lock string
		if err := database.Pool.QueryRow(ctx, `select last_request_at, xmax::text from people where email = $1`, login).Scan(&got, &lock); err != nil {
			t.Fatal(err)
		}
		if got == nil || (age == 15*time.Minute && !got.Equal(old)) || (age == 2*time.Hour && !got.After(old.Add(time.Hour))) {
			t.Errorf("last_request_at after a request, prior age %s: got %v, previous %v", age, got, old)
		}
		if age == 15*time.Minute && lock != oldLock {
			t.Errorf("a fresh row took a tuple lock: xmax changed from %s to %s", oldLock, lock)
		}
	}
}

// A person's first request in an hour stores that request in a transaction of its own before the
// request's own change begins. The limit on the request's waits for its turn is still in force after it.
//
// Control: writeStaleRequest on the request's context as it is, and the write waits on past its limit.
func TestTheRecordOfARequestLeavesTheLimitOnItsWaitsInForce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	for name, record := range map[string]func(context.Context, string) error{"Record": people.Record, "RecordRequest": people.RecordRequest} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			email, busy := strings.ToLower(name)+"@example.test", store.IssueOwner("TRN-"+name)
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, last_request_at) values ($1, now() - interval '2 hours')`, email); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := store.LockOwner(t.Context(), holder, busy); err != nil {
				t.Fatalf("hold the lock that the request waits for: %v", err)
			}

			ctx, cancel := context.WithTimeout(store.WithTurnRequest(store.WithTurnWait(t.Context(), 200*time.Millisecond)), 5*time.Second)
			defer cancel()
			if err := record(ctx, email); err != nil {
				t.Fatal(err)
			}
			var stored bool
			if err := database.Pool.QueryRow(t.Context(), `select last_request_at > now() - interval '1 hour' from people where email = $1`, email).Scan(&stored); err != nil || !stored {
				t.Fatalf("the request was stored: %t (%v), want it stored, so that its transaction committed", stored, err)
			}
			tx, err := database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, busy) })
			if err == nil {
				_ = tx.Rollback(context.Background())
			}
			var refused *store.TurnRefusedError
			if !errors.As(err, &refused) {
				t.Errorf("the request's write behind a busy lock ended with %v, want a refusal at its limit", err)
			}
		})
	}
}

func TestTwoFirstRequestsOfOnePersonStoreOneRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const login = "two-first-requests@example.test"
	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = first.Rollback(context.Background()) })
	if _, err := first.Exec(ctx, `insert into people (email, last_request_at) values ($1, now())`, login); err != nil {
		t.Fatalf("create the person in a transaction still open: %v", err)
	}
	recorded := make(chan error, 1)
	go func() { recorded <- people.Record(ctx, login) }()
	storetest.WaitForLockWaiters(t, first, 1)
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second request's record", recorded); err != nil {
		t.Fatalf("the second first request answered %v, want nil", err)
	}
	var rows, requests int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(last_request_at) from people where email = $1`, login).Scan(&rows, &requests); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || requests != 1 {
		t.Errorf("the person has %d rows, %d with a last request; want one, with it", rows, requests)
	}
}

// The server records a request each time it resolves its caller again, and stores one an hour at
// most, so a request within the hour of the last one costs one statement: no transaction and no lock
// wait. So does the first request of a person with no row, whom Record adds in that statement and
// RecordRequest never adds.
// The pool's own statements are no part of that cost, and how long the machine takes decides whether
// it sends one: a ping of a connection idle for over a second, and a new connection's setup.
// Control: Record that begins with writeRow sends its transaction each time.
func TestPgPeopleStoreRecordsARequestWithinTheHourInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := &storetest.SentStatements{}
	database := storetest.Open(t)
	people := NewPgPeopleStore(storetest.SentStore(t, database, sent).Pool, testSigningKey(), nil)
	const login = "repeated-request@example.test"
	if err := people.Record(ctx, login); err != nil {
		t.Fatal(err)
	}
	for _, write := range []struct {
		name   string
		record func(context.Context, string) error
		login  string
	}{
		{"Record of a person with no row", people.Record, "first-request@example.test"},
		{"Record of that person's next request", people.Record, "first-request@example.test"},
		{"Record of a request within the hour", people.Record, login},
		{"RecordRequest of a request within the hour", people.RecordRequest, login},
		{"RecordRequest of a person with no row", people.RecordRequest, "nobody@example.test"},
	} {
		before := len(sent.Statements())
		if err := write.record(ctx, write.login); err != nil {
			t.Fatal(err)
		}
		if blind := sent.Blind(); len(blind) > 0 {
			t.Fatalf("the statement recorder could not read what the store sent: %v", blind)
		}
		got := slices.DeleteFunc(sent.Statements()[before:], func(statement storetest.SentStatement) bool {
			return strings.TrimSpace(statement.SQL) == storetest.PoolPing || statement.ConnectHook()
		})
		if len(got) != 1 {
			t.Errorf("%s sent %d statements, want one: %v", write.name, len(got), got)
		}
	}
	for login, want := range map[string]bool{"first-request@example.test": true, "nobody@example.test": false} {
		var stored bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from people where email = $1 and last_request_at is not null)`, login).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != want {
			t.Errorf("a row with the request of %s stands: %t, want %t", login, stored, want)
		}
	}
}

// A sign-in and a confirmation are each dated by the database's now(), and Membership answers the
// confirmation's age by the database's clock: a row aged ninety minutes in SQL reads ninety minutes
// old, and the confirmation that follows reads new again. Each age is held to the span between two
// readings of the database's clock around its write and its read (confirmedBetween), so no verdict
// depends on how long the machine takes between them.
func TestPgPeopleStoreKeepsEachPersonsMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	email := "person-" + randomDatabaseSuffix(t) + "@d.example"

	if _, found, err := people.Membership(ctx, email); err != nil || found {
		t.Fatalf("membership before any sign-in: found=%t err=%v, want not found", found, err)
	}
	before := databaseNow(t, database.Pool)
	if err := people.SignIn(ctx, email, "refresh-1", ""); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	if err := people.Record(ctx, email); err != nil {
		t.Fatalf("record: %v", err)
	}
	membership, found, err := people.Membership(ctx, email)
	after := databaseNow(t, database.Pool)
	if err != nil || !found || membership.RefreshToken != "refresh-1" || !confirmedBetween(membership, 0, before, after) {
		t.Fatalf("membership after sign-in = %#v found=%t err=%v, want refresh-1 confirmed by the sign-in, at most %s ago (the database's clock from before the sign-in to after the read)",
			membership, found, err, after.Sub(before))
	}

	before = databaseNow(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '90 minutes' where email = $1`, email); err != nil {
		t.Fatalf("date the confirmation ninety minutes back: %v", err)
	}
	membership, _, err = people.Membership(ctx, email)
	after = databaseNow(t, database.Pool)
	if err != nil || !confirmedBetween(membership, 90*time.Minute, before, after) {
		t.Fatalf("membership dated ninety minutes back = %#v err=%v, want confirmed ninety minutes ago and at most %s more (the database's clock from before the update to after the read)",
			membership, err, after.Sub(before))
	}
	before = databaseNow(t, database.Pool)
	if confirmed, err := people.ConfirmJudged(ctx, email, membership, "refresh-2", ""); err != nil || !confirmed {
		t.Fatalf("confirm: confirmed %t, %v; want true", confirmed, err)
	}
	membership, _, err = people.Membership(ctx, email)
	after = databaseNow(t, database.Pool)
	if err != nil || membership.RefreshToken != "refresh-2" || !confirmedBetween(membership, 0, before, after) {
		t.Fatalf("membership after confirm = %#v err=%v, want refresh-2 confirmed by the confirmation, at most %s ago (the database's clock from before the confirmation to after the read)",
			membership, err, after.Sub(before))
	}

	if err := people.End(ctx, email); err != nil {
		t.Fatalf("end: %v", err)
	}
	membership, found, err = people.Membership(ctx, email)
	if err != nil || !found || membership.RefreshToken != "" || membership.Confirmed {
		t.Fatalf("membership after end = %#v found=%t err=%v, want the person kept with neither", membership, found, err)
	}
}

func confirmedBetween(membership auth.PersonMembership, staged time.Duration, before, after time.Time) bool {
	return membership.Confirmed && membership.ConfirmedAge >= staged && membership.ConfirmedAge <= staged+after.Sub(before)
}

// People are named by lowercase email; the table refuses any other spelling, so no writer can
// make one person two rows.
func TestPeopleTableRefusesAnEmailThatIsNotLowercase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	for _, email := range []string{"Sami@d.example", ""} {
		if err := people.Record(ctx, email); err == nil {
			t.Errorf("Record(%q) was accepted", email)
		}
	}
}

func storedRefreshToken(t *testing.T, database *store.Store, email string) *string {
	t.Helper()
	var stored *string
	if err := database.Pool.QueryRow(context.Background(), `select refresh_token from people where email = $1`, email).Scan(&stored); err != nil {
		t.Fatalf("read the stored refresh token of %s: %v", email, err)
	}
	return stored
}

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}

func revokingPool(t *testing.T) (*oidctest.Issuer, *oidc.CodeFlow) {
	t.Helper()
	pool := oidctest.New(t)
	pool.EnableCodeFlow(pool.PublishKey(t, "pool-key"), "dispatch-client", "client-secret")
	return pool, oidc.NewCodeFlow(pool.URL(), "dispatch-client", "client-secret", "", oidc.WithWaitArm(testwait.BoundArm(t)))
}

func storePlainRefreshToken(t *testing.T, database *store.Store, email, token string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, refresh_token, confirmed_at) values ($1, $2, $3)
		on conflict (email) do update
		set signed_in_at = now(), refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at
	`, email, token, time.Now()); err != nil {
		t.Fatalf("store the refresh token of %s in plain text: %v", email, err)
	}
}

func retireLines(logs *logtest.Buffer) int {
	return strings.Count(logs.String(), "the sign-in pool did not revoke a refresh token stored in plain text")
}

// The row a backup copies never holds the refresh token: a sign-in and a confirmation each store it
// sealed under the signing key, in the versioned format, and only a store under that key opens it.
func TestPgPeopleStoreSealsTheRefreshTokenAtRest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	email := "sealed-" + randomDatabaseSuffix(t) + "@d.example"
	for _, write := range []struct {
		name  string
		write func(token string) error
	}{
		{"sign-in", func(token string) error { return people.SignIn(ctx, email, token, "") }},
		{"confirmation", func(token string) error {
			judged, _, err := people.Membership(ctx, email)
			if err != nil {
				return err
			}
			if confirmed, err := people.ConfirmJudged(ctx, email, judged, token, ""); err != nil || !confirmed {
				return fmt.Errorf("confirmed %t: %w", confirmed, err)
			}
			return nil
		}},
	} {
		token := "refresh-" + write.name + "-" + randomDatabaseSuffix(t)
		before := databaseNow(t, database.Pool)
		if err := write.write(token); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		stored := storedRefreshToken(t, database, email)
		if stored == nil {
			t.Fatalf("after the %s the row holds no refresh token", write.name)
		}
		if strings.Contains(*stored, token) || !strings.HasPrefix(*stored, "v1:") {
			t.Fatalf("after the %s the row holds %q, want the token sealed in the v1: format", write.name, *stored)
		}
		membership, found, err := people.Membership(ctx, email)
		after := databaseNow(t, database.Pool)
		if err != nil || !found || membership.RefreshToken != token || !confirmedBetween(membership, 0, before, after) {
			t.Fatalf("membership after the %s = %#v found=%t err=%v, want %s confirmed by the %s, at most %s ago (the database's clock from before the %s to after the read)",
				write.name, membership, found, err, token, write.name, after.Sub(before), write.name)
		}
	}
}

// A refresh token that does not open is no refresh token: one sealed under another signing key (the
// key rotated), one sealed for another person (a value moved between rows), and one stored in plain
// text. Each read answers none, so the person signs in again, and logs that, naming the person and
// never the value; the read writes nothing and asks the pool nothing. The person's next sign-in
// replaces the value, revoking one in plain text first; a sealed value is never sent to the pool.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the line the people store logs for a token that does not open.
func TestPgPeopleStoreReadsARefreshTokenThatDoesNotOpenAsNone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	for name, unopened := range map[string]struct {
		store   func(t *testing.T, people *PgPeopleStore, email, token string)
		revoked bool
	}{
		"sealed under another signing key": {store: func(t *testing.T, _ *PgPeopleStore, email, token string) {
			if err := NewPgPeopleStore(database.Pool, auth.SingleSigningKey("rotated-signing-key"), nil).SignIn(ctx, email, token, ""); err != nil {
				t.Fatal(err)
			}
		}},
		"sealed for another person": {store: func(t *testing.T, people *PgPeopleStore, email, token string) {
			other := "other-" + email
			if err := people.SignIn(ctx, other, token, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at) select $1, refresh_token, confirmed_at from people where email = $2`, email, other); err != nil {
				t.Fatal(err)
			}
		}},
		"stored in plain text": {store: func(t *testing.T, _ *PgPeopleStore, email, token string) {
			storePlainRefreshToken(t, database, email, token)
		}, revoked: true},
	} {
		t.Run(name, func(t *testing.T) {
			pool, flow := revokingPool(t)
			people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
			email := "unopened-" + randomDatabaseSuffix(t) + "@d.example"
			token := "refresh-" + randomDatabaseSuffix(t)
			unopened.store(t, people, email, token)
			stored := storedRefreshToken(t, database, email)
			if stored == nil {
				t.Fatal("the row holds no refresh token to read")
			}
			logs := captureLogs(t)
			for read := range 2 {
				membership, found, err := people.Membership(ctx, email)
				if err != nil || !found || membership.RefreshToken != "" || membership.Confirmed {
					t.Fatalf("read %d: membership = %#v found=%t err=%v, want the person with no refresh token or confirmation", read, membership, found, err)
				}
			}
			if kept := storedRefreshToken(t, database, email); kept == nil || *kept != *stored {
				t.Errorf("the row holds %v after the reads, want the value the reads found, unchanged", kept)
			}
			if got := pool.RevocationRequests(); len(got) != 0 {
				t.Errorf("the reads sent %q to the sign-in pool, want nothing", got)
			}
			out := logs.String()
			if count := strings.Count(out, "a stored refresh token did not open"); count != 2 || !strings.Contains(out, email) {
				t.Errorf("logged %d lines naming the unopened token, want one per read naming %s:\n%s", count, email, out)
			}
			if strings.Contains(out, token) || strings.Contains(out, *stored) {
				t.Errorf("the log carries the stored value:\n%s", out)
			}
			if err := people.SignIn(ctx, email, "refresh-again", ""); err != nil {
				t.Fatal(err)
			}
			if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "refresh-again" {
				t.Errorf("membership after signing in again = %#v err=%v, want refresh-again", membership, err)
			}
			var want []string
			if unopened.revoked {
				want = []string{token}
			}
			if got := pool.RevocationRequests(); !reflect.DeepEqual(got, want) {
				t.Errorf("signing in again sent %q to the sign-in pool, want %q", got, want)
			}
		})
	}
}

// A boot retires every refresh token people holds in plain text: it revokes each at the sign-in
// pool, then forgets it with its confirmation, keeping the person. A sealed token is never sent to
// the pool and stays, as does a person holding none, and a second boot finds nothing to do.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read that the retirement logs no token.
func TestRetirePlainRefreshTokensRevokesEachThenForgetsIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool, flow := revokingPool(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
	storePlainRefreshToken(t, database, "plain-1@d.example", "plain-token-1")
	storePlainRefreshToken(t, database, "plain-2@d.example", "plain-token-2")
	if err := people.SignIn(ctx, "sealed@d.example", "sealed-token", ""); err != nil {
		t.Fatal(err)
	}
	sealed := storedRefreshToken(t, database, "sealed@d.example")
	if err := people.Record(ctx, "recorded@d.example"); err != nil {
		t.Fatal(err)
	}

	logs := captureLogs(t)
	retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil)
	if err != nil || retired != 2 || failed != 0 {
		t.Fatalf("RetirePlainRefreshTokens = %d retired, %d failed, %v; want 2, 0", retired, failed, err)
	}
	if got, want := pool.RevocationRequests(), []string{"plain-token-1", "plain-token-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the sign-in pool was sent %q to revoke, want %q: each plain token once, nothing sealed", got, want)
	}
	for _, email := range []string{"plain-1@d.example", "plain-2@d.example", "recorded@d.example"} {
		membership, found, err := people.Membership(ctx, email)
		if err != nil || !found || membership.RefreshToken != "" || membership.Confirmed {
			t.Errorf("%s after the boot = %#v found=%t err=%v, want the person kept with no refresh token or confirmation", email, membership, found, err)
		}
	}
	if kept := storedRefreshToken(t, database, "sealed@d.example"); kept == nil || *kept != *sealed {
		t.Errorf("the sealed row holds %v after the boot, want its sealed value unchanged", kept)
	}
	if membership, _, err := people.Membership(ctx, "sealed@d.example"); err != nil || membership.RefreshToken != "sealed-token" {
		t.Errorf("the sealed sign-in after the boot = %#v err=%v, want sealed-token", membership, err)
	}
	if strings.Contains(logs.String(), "plain-token") {
		t.Errorf("the log carries a token:\n%s", logs.String())
	}

	if retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil); err != nil || retired != 0 || failed != 0 {
		t.Errorf("a second boot = %d retired, %d failed, %v; want nothing to do", retired, failed, err)
	}
	if got := pool.RevocationRequests(); len(got) != 2 {
		t.Errorf("after a second boot the sign-in pool was sent %q, want nothing more", got)
	}
}

// A token the sign-in pool does not revoke stays in its row, for the next boot to try again: the
// boot logs one ERROR naming the person and the pool's HTTP status, never the value, and counts
// it. The next boot the pool answers retires it.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the ERROR the retirement logs.
func TestRetirePlainRefreshTokensLeavesATokenThePoolDidNotRevoke(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool, flow := revokingPool(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
	email := "plain@d.example"
	storePlainRefreshToken(t, database, email, "plain-token")
	pool.FailRevocation(http.StatusServiceUnavailable, "")

	logs := captureLogs(t)
	if retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil); err != nil || retired != 0 || failed != 1 {
		t.Fatalf("a boot the pool refuses = %d retired, %d failed, %v; want 0, 1", retired, failed, err)
	}
	if kept := storedRefreshToken(t, database, email); kept == nil || *kept != "plain-token" {
		t.Fatalf("the row holds %v after a revocation the pool refused, want the token kept for the next attempt", kept)
	}
	out := logs.String()
	if retireLines(logs) != 1 || !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "email="+email) || !strings.Contains(out, "HTTP 503") {
		t.Errorf("logged, want one ERROR naming %s and HTTP 503:\n%s", email, out)
	}
	if strings.Contains(out, "plain-token") {
		t.Errorf("the log carries the token:\n%s", out)
	}

	pool.FailRevocation(0, "")
	if retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil); err != nil || retired != 1 || failed != 0 {
		t.Fatalf("the next boot = %d retired, %d failed, %v; want 1, 0", retired, failed, err)
	}
	if kept := storedRefreshToken(t, database, email); kept != nil {
		t.Errorf("the row holds %q after the pool revoked it, want it forgotten", *kept)
	}
}

// The retirement runs at every boot, not once: a token a task of the earlier release stores in
// plain text after this release booted (during the roll, or after a rollback) is retired at the
// next boot.
func TestRetirePlainRefreshTokensRetiresATokenStoredAfterTheLastBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool, flow := revokingPool(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
	boot := func() (retired, failed int) {
		t.Helper()
		retired, failed, err := people.RetirePlainRefreshTokens(ctx, nil)
		if err != nil {
			t.Fatalf("RetirePlainRefreshTokens: %v", err)
		}
		return retired, failed
	}
	if retired, failed := boot(); retired != 0 || failed != 0 {
		t.Fatalf("the first boot = %d retired, %d failed, want nothing to do", retired, failed)
	}
	email := "rolled-back@d.example"
	storePlainRefreshToken(t, database, email, "stored-after-the-boot")
	if retired, failed := boot(); retired != 1 || failed != 0 {
		t.Errorf("the next boot = %d retired, %d failed, want 1, 0", retired, failed)
	}
	if kept := storedRefreshToken(t, database, email); kept != nil {
		t.Errorf("after the next boot the row holds %q, want it forgotten", *kept)
	}
	if got := pool.RevocationRequests(); !reflect.DeepEqual(got, []string{"stored-after-the-boot"}) {
		t.Errorf("the sign-in pool was sent %q, want the token stored after the first boot", got)
	}
}

// A sign-in replaces the refresh token a row holds; one in plain text is retired first, so the
// replacement never forgets a token the pool still accepts without revoking it. When the pool does
// not revoke it, the sign-in proceeds (the person just signed in at the pool) and logs a line of its
// own, apart from the boot's, naming the person to sign out at the pool and the status, never the
// value: no later boot will see that token.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the line a sign-in logs for a token the pool did not revoke.
func TestPgPeopleStoreSignInRetiresThePlainTokenItReplaces(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const told = "told-by-the-pool-not-a-secret"
	for _, status := range []int{0, http.StatusBadRequest, http.StatusTemporaryRedirect} {
		pool, flow := revokingPool(t)
		people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
		email := "replaced-" + randomDatabaseSuffix(t) + "@d.example"
		plain := "plain-" + randomDatabaseSuffix(t)
		storePlainRefreshToken(t, database, email, plain)
		fields := "upstream_status=400 upstream_code=invalid_request"
		if status == http.StatusTemporaryRedirect {
			pool.RedirectRevocation("http://[" + told)
			fields = "*url.Error"
		} else {
			pool.FailRevocation(status, "invalid_request")
		}
		logs := captureLogs(t)
		if err := people.SignIn(ctx, email, "refresh-fresh", ""); err != nil {
			t.Fatalf("pool answering %d: sign in: %v", status, err)
		}
		if got := pool.RevocationRequests(); !reflect.DeepEqual(got, []string{plain}) {
			t.Errorf("pool answering %d: the sign-in sent %q to revoke, want the plain token it replaces", status, got)
		}
		if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "refresh-fresh" {
			t.Errorf("pool answering %d: membership = %#v err=%v, want the new sign-in's refresh-fresh", status, membership, err)
		}
		out := logs.String()
		replaced := strings.Count(out, "a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool")
		if status == 0 && (replaced != 0 || retireLines(logs) != 0) {
			t.Errorf("pool answering 0: logged, want nothing:\n%s", out)
		}
		if status != 0 && (replaced != 1 || retireLines(logs) != 0 || !strings.Contains(out, "email="+email) || !strings.Contains(out, fields)) {
			t.Errorf("pool answering %d: logged, want one sign-in line naming %s and %s, and no boot line:\n%s", status, email, fields, out)
		}
		if strings.Contains(out, plain) || strings.Contains(out, told) {
			t.Errorf("pool answering %d: the log carries the token or the address the pool named:\n%s", status, out)
		}
	}
}

// retire forgets the token only while the row still holds the value the sweep read: a sign-in
// recorded since keeps its own refresh token.
func TestRetireKeepsASignInRecordedSinceTheRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	_, flow := revokingPool(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), flow)
	email := "raced@d.example"
	if err := people.SignIn(ctx, email, "refresh-new", ""); err != nil {
		t.Fatal(err)
	}
	if err := people.retire(ctx, email, "plain-the-sweep-read"); err != nil {
		t.Fatal(err)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "refresh-new" {
		t.Errorf("membership = %#v err=%v, want the later sign-in's refresh-new", membership, err)
	}
}

func sessionGeneration(t *testing.T, sessions *PgSessionStore, login string) (int64, bool) {
	t.Helper()
	generation, found, err := sessions.CurrentSessionGeneration(context.Background(), login)
	if err != nil {
		t.Fatalf("read the session generation of %s: %v", login, err)
	}
	return generation, found
}

// In domain mode the row holds the Google account's subject. A sign-in under the subject the row
// holds keeps the address's sessions; one under another subject (a deleted account's address
// given to a new account) ends every session of the address and records the new subject, logging
// the address. A sign-in under a group neither reads nor writes the subject, and ending a sign-in
// keeps it, so the next account's sign-in is still compared with it.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the WARN a sign-in under another subject logs.
func TestPgPeopleStoreEndsTheSessionsOfAnAddressAnotherGoogleAccountSignsInTo(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	const email = "a.person@example.com"
	membership := func() auth.PersonMembership {
		t.Helper()
		membership, found, err := people.Membership(ctx, email)
		if err != nil || !found {
			t.Fatalf("membership of %s: found=%t err=%v", email, found, err)
		}
		return membership
	}
	logs := captureLogs(t)

	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-1", "", "", nil); err != nil {
		t.Fatalf("first sign-in: %v", err)
	}
	if got := membership(); got.Subject != "subject-1" || got.RefreshToken != "refresh-1" {
		t.Fatalf("membership after the first sign-in = %#v, want subject-1 with refresh-1", got)
	}
	if _, found := sessionGeneration(t, sessions, email); found {
		t.Fatal("a first sign-in under a subject touched user_sessions")
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-2", "", "", nil); err != nil {
		t.Fatalf("sign-in under the same subject: %v", err)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation {
		t.Fatalf("a sign-in under the subject the row holds moved the generation from %d to %d", generation, got)
	}
	if strings.Contains(logs.String(), "another Google account") {
		t.Fatalf("a sign-in under the same subject logged a revoke:\n%s", logs.String())
	}

	if _, err := people.SignInSubject(ctx, email, "subject-2", "refresh-3", "", "", nil); err != nil {
		t.Fatalf("sign-in under another subject: %v", err)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation+1 {
		t.Fatalf("a sign-in under another subject left the generation at %d, want %d: every earlier cookie ended", got, generation+1)
	}
	if got := membership(); got.Subject != "subject-2" || got.RefreshToken != "refresh-3" {
		t.Fatalf("membership after another subject's sign-in = %#v, want subject-2 with refresh-3", got)
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "another Google account") || !strings.Contains(out, "email="+email) {
		t.Errorf("the revoke was not logged at WARN with the address:\n%s", out)
	}

	if err := people.SignIn(ctx, email, "refresh-4", ""); err != nil {
		t.Fatalf("sign-in under a group: %v", err)
	}
	if got := membership(); got.Subject != "subject-2" || got.RefreshToken != "refresh-4" {
		t.Fatalf("membership after a group sign-in = %#v, want subject-2 kept with refresh-4", got)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation+1 {
		t.Fatalf("a group sign-in moved the generation to %d", got)
	}
	if err := people.End(ctx, email); err != nil {
		t.Fatal(err)
	}
	if got := membership(); got.Subject != "subject-2" || got.RefreshToken != "" {
		t.Fatalf("membership after End = %#v, want subject-2 kept with no refresh token", got)
	}

	if err := people.Record(ctx, "recorded@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := people.SignInSubject(ctx, "recorded@example.com", "subject-3", "refresh-5", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if generation, found := sessionGeneration(t, sessions, "recorded@example.com"); !found || generation != 1 {
		t.Errorf("session generation %d (row %t) after a recorded person's first domain sign-in, want 1: an unrecorded subject ends any session the row already had", generation, found)
	}

	if _, err := people.SignInSubject(ctx, "brand-new@example.com", "subject-4", "refresh-6", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, found := sessionGeneration(t, sessions, "brand-new@example.com"); found {
		t.Error("a sign-in whose own insert created the row touched user_sessions")
	}
}

// The revoke and the new subject commit together: a revoke that fails leaves the row's subject and
// refresh token as they were, so the next sign-in under the new subject revokes again.
func TestPgPeopleStoreRecordsNoSubjectWhoseRevokeFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	const email = "a.person@example.com"
	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-1", "", "", nil); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_session_revoke() returns trigger language plpgsql as $$ begin raise exception 'the test refuses every revoke'; end $$;
		create trigger refuse_session_revoke before insert or update on user_sessions for each row execute function refuse_session_revoke();
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := people.SignInSubject(ctx, email, "subject-2", "refresh-2", "", "", nil); err == nil || !strings.Contains(err.Error(), "the test refuses every revoke") {
		t.Fatalf("a sign-in whose revoke fails: err = %v, want the revoke's error", err)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.Subject != "subject-1" || membership.RefreshToken != "refresh-1" {
		t.Fatalf("membership after the failed revoke = %#v err=%v, want subject-1 and refresh-1 as they were", membership, err)
	}
	if _, err := database.Pool.Exec(ctx, `drop trigger refuse_session_revoke on user_sessions`); err != nil {
		t.Fatal(err)
	}
	if _, err := people.SignInSubject(ctx, email, "subject-2", "refresh-2", "", "", nil); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation+1 {
		t.Fatalf("the retry left the generation at %d, want %d", got, generation+1)
	}
}

// Two first sign-ins to one address at once, each under its own Google account: the second waits
// for the first to commit and then ends the first's sessions, as it would had the first committed
// before it began. The first is held mid-transaction, its row written and not committed. The second
// runs on a connection of its own, and the test commits the first only once that backend queues
// behind the first's (storetest.WaitForQueuedBehind): another session of the database waiting on a
// lock would otherwise let the first commit before the second reached it.
func TestPgPeopleStoreEndsTheSessionsOfAConcurrentFirstSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	sessions := NewPgSessionStore(database.Pool)
	const email = "a.person@example.com"
	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err := first.Exec(ctx, `insert into people (email, refresh_token, confirmed_at, sub) values ($1, 'v1:first', now(), 'subject-1')`, email); err != nil {
		t.Fatal(err)
	}
	signingIn := storetest.SingleConnection(t, database)
	people := NewPgPeopleStore(signingIn.Pool, testSigningKey(), nil)
	var secondPID uint32
	if err := signingIn.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&secondPID); err != nil {
		t.Fatalf("read the backend the second sign-in runs on: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := people.SignInSubject(ctx, email, "subject-2", "refresh-2", "", "", nil)
		second <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, first, secondPID, second); early {
		t.Fatalf("the second sign-in finished while the first was uncommitted: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second sign-in's answer once the first committed", second); err != nil {
		t.Fatalf("the second sign-in: %v", err)
	}
	if generation, found := sessionGeneration(t, sessions, email); !found || generation != 1 {
		t.Fatalf("session generation %d (row %t) after a second account's concurrent first sign-in, want 1: the first account's sessions ended", generation, found)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.Subject != "subject-2" || membership.RefreshToken != "refresh-2" {
		t.Fatalf("membership = %#v err=%v, want subject-2 with refresh-2", membership, err)
	}
}

// ConfirmJudged writes only while the row holds the sign-in it was given: it leaves the row of a
// later sign-in, of the same Google account or another, one sealed under a signing key the store
// does not hold included, of another process's confirmation and of a sign-out. A confirmation that
// kept the token sealed it again, to other bytes, and is the same sign-in.
func TestPgPeopleStoreConfirmJudgedKeepsWhatReplacedTheSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	rotated := NewPgPeopleStore(database.Pool, auth.SingleSigningKey("rotated-signing-key"), nil)
	const email = "a.person@example.com"
	signIn := func(store *PgPeopleStore, subject, token string) func(auth.PersonMembership) error {
		return func(auth.PersonMembership) error {
			_, err := store.SignInSubject(ctx, email, subject, token, "", "", nil)
			return err
		}
	}
	confirm := func(token string) func(auth.PersonMembership) error {
		return func(judged auth.PersonMembership) error {
			confirmed, err := people.ConfirmJudged(ctx, email, judged, token, "")
			if err == nil && !confirmed {
				err = errors.New("the confirmation wrote nothing")
			}
			return err
		}
	}
	row := func() (stored *string, confirmedAt *time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select refresh_token, confirmed_at from people where email = $1`, email).Scan(&stored, &confirmedAt); err != nil {
			t.Fatal(err)
		}
		return stored, confirmedAt
	}
	for _, since := range []struct {
		name  string
		write func(judged auth.PersonMembership) error
		kept  bool
	}{
		{"nothing", func(auth.PersonMembership) error { return nil }, true},
		{"a confirmation that kept the token", confirm("refresh-1"), true},
		{"a confirmation with a new token", confirm("refresh-2"), false},
		{"a later sign-in", signIn(people, "subject-1", "refresh-2"), false},
		{"a later sign-in sealed under another signing key", signIn(rotated, "subject-1", "refresh-2"), false},
		{"another Google account's sign-in", signIn(people, "subject-2", "refresh-1"), false},
		{"a sign-out", func(auth.PersonMembership) error { return people.End(ctx, email) }, false},
	} {
		if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-1", "", "", nil); err != nil {
			t.Fatal(err)
		}
		judged, _, err := people.Membership(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if err := since.write(judged); err != nil {
			t.Fatalf("%s: %v", since.name, err)
		}
		token, confirmedAt := row()
		confirmed, err := people.ConfirmJudged(ctx, email, judged, "refresh-late", "")
		if err != nil || confirmed != since.kept {
			t.Fatalf("ConfirmJudged after %s: confirmed %t, %v; want %t", since.name, confirmed, err, since.kept)
		}
		if since.kept {
			if got, _, err := people.Membership(ctx, email); err != nil || got.RefreshToken != "refresh-late" || !got.Confirmed || got.Subject != "subject-1" {
				t.Fatalf("membership after %s and a confirmation = %#v err=%v, want refresh-late confirmed under subject-1", since.name, got, err)
			}
			continue
		}
		if gotToken, gotConfirmedAt := row(); !reflect.DeepEqual(gotToken, token) || !reflect.DeepEqual(gotConfirmedAt, confirmedAt) {
			t.Fatalf("ConfirmJudged after %s changed the stored refresh token or confirmation", since.name)
		}
	}
	if confirmed, err := people.ConfirmJudged(ctx, "nobody@example.com", auth.PersonMembership{RefreshToken: "refresh-1"}, "refresh-late", ""); err != nil || confirmed {
		t.Fatalf("ConfirmJudged of no row: confirmed %t, %v; want false", confirmed, err)
	}
}

// EndJudged ends a sign-in only while the row holds the sign-in it was given: it leaves the row and
// the sessions of a later sign-in, one sealed under a signing key the store does not hold included,
// and of a sign-out. A confirmation that kept the token sealed it again, to other bytes, and is the
// same sign-in: its end advances the generation and forgets the token with its confirmation,
// keeping the subject.
func TestPgPeopleStoreEndJudgedEndsOnlyTheSignInThatHoldsItsToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	rotated := NewPgPeopleStore(database.Pool, auth.SingleSigningKey("rotated-signing-key"), nil)
	sessions := NewPgSessionStore(database.Pool)
	const email = "a.person@example.com"
	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-1", "", "", nil); err != nil {
		t.Fatal(err)
	}
	judged, _, err := people.Membership(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	for _, since := range []struct {
		name  string
		write func() error
	}{
		{"a later sign-in", func() error {
			_, err := people.SignInSubject(ctx, email, "subject-1", "refresh-2", "", "", nil)
			return err
		}},
		{"a later sign-in sealed under another signing key", func() error {
			_, err := rotated.SignInSubject(ctx, email, "subject-1", "refresh-3", "", "", nil)
			return err
		}},
		{"a sign-out", func() error { return people.End(ctx, email) }},
	} {
		if err := since.write(); err != nil {
			t.Fatalf("%s: %v", since.name, err)
		}
		before := storedRefreshToken(t, database, email)
		if ended, err := people.EndJudged(ctx, email, judged, auth.EndForget); err != nil || ended {
			t.Fatalf("EndJudged after %s: ended %t, %v; want false", since.name, ended, err)
		}
		if after := storedRefreshToken(t, database, email); !reflect.DeepEqual(after, before) {
			t.Fatalf("EndJudged after %s changed the stored refresh token", since.name)
		}
		if got, _ := sessionGeneration(t, sessions, email); got != generation {
			t.Fatalf("EndJudged after %s moved the generation from %d to %d", since.name, generation, got)
		}
	}
	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-4", "", "", nil); err != nil {
		t.Fatal(err)
	}
	judged, _, err = people.Membership(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	sealed := storedRefreshToken(t, database, email)
	if confirmed, err := people.ConfirmJudged(ctx, email, judged, judged.RefreshToken, ""); err != nil || !confirmed {
		t.Fatalf("a confirmation that kept the token: confirmed %t, %v; want true", confirmed, err)
	}
	if resealed := storedRefreshToken(t, database, email); resealed == nil || reflect.DeepEqual(resealed, sealed) {
		t.Fatal("the confirmation that kept the token left the same sealed bytes, want the token sealed again")
	}
	if ended, err := people.EndJudged(ctx, email, judged, auth.EndForget); err != nil || !ended {
		t.Fatalf("EndJudged of the token the row holds: ended %t, %v; want true", ended, err)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "" || membership.Confirmed || membership.Subject != "subject-1" {
		t.Fatalf("after EndJudged: %#v, %v, want no refresh token or confirmation, and subject-1 kept", membership, err)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation+1 {
		t.Fatalf("EndJudged left the generation at %d, want %d", got, generation+1)
	}
	if ended, err := people.EndJudged(ctx, "nobody@example.com", judged, auth.EndForget); err != nil || ended {
		t.Fatalf("EndJudged of no row: ended %t, %v; want false", ended, err)
	}
}

// A sign-in that has written the row and not committed when EndJudged reaches it is compared as it
// commits: the end waits for the row, and then leaves the new token and the sessions.
func TestPgPeopleStoreEndJudgedWaitsForASignInUnderWay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	const email = "a.person@example.com"
	if err := people.SignIn(ctx, email, "refresh-1", ""); err != nil {
		t.Fatal(err)
	}
	judged, _, err := people.Membership(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	signingIn, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = signingIn.Rollback(ctx) }()
	if _, err := signingIn.Exec(ctx, `update people set signed_in_at = now(), refresh_token = $2, confirmed_at = now() where email = $1`, email, people.seal.seal(email, "refresh-2")); err != nil {
		t.Fatal(err)
	}
	ending := storetest.SingleConnection(t, database)
	var endingPID uint32
	if err := ending.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&endingPID); err != nil {
		t.Fatalf("read the backend the end runs on: %v", err)
	}
	type answer struct {
		ended bool
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		ended, err := NewPgPeopleStore(ending.Pool, testSigningKey(), nil).EndJudged(ctx, email, judged, auth.EndForget)
		answered <- answer{ended, err}
	}()
	if got, early := storetest.WaitForQueuedBehind(t, signingIn, endingPID, answered); early {
		t.Fatalf("the end answered %t, %v while the sign-in was uncommitted", got.ended, got.err)
	}
	if err := signingIn.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the end's answer once the sign-in committed", answered); got.err != nil || got.ended {
		t.Fatalf("EndJudged of refresh-1 under a sign-in with refresh-2: ended %t, %v; want false", got.ended, got.err)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "refresh-2" || !membership.Confirmed {
		t.Fatalf("membership after the end: %#v, %v, want refresh-2 and its confirmation", membership, err)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation {
		t.Fatalf("the end moved the generation from %d to %d", generation, got)
	}
}
