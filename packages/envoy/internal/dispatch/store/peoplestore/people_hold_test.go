package peoplestore

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requirePeopleDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the people store's tests of a hold need a disposable test database server", storetest.DatabaseURLEnv)
	}
}

type peopleRow struct {
	SignedInAt         time.Time
	RefreshToken       *string
	ConfirmedAt        *time.Time
	HeldSince          *time.Time
	HeldEarlierSub     *string
	SignedOutAt        *time.Time
	HostedDomain       *string
	ConfirmTriedAt     *time.Time
	OutlivingCheckedAt *time.Time
}

func readPeopleRow(t *testing.T, database *store.Store, email string) peopleRow {
	t.Helper()
	var row peopleRow
	if err := database.Pool.QueryRow(context.Background(), `
		select signed_in_at, refresh_token, confirmed_at, held_since, held_earlier_sub, signed_out_at,
		       hosted_domain, confirm_tried_at, outliving_checked_at
		from people where email = $1
	`, email).Scan(&row.SignedInAt, &row.RefreshToken, &row.ConfirmedAt, &row.HeldSince, &row.HeldEarlierSub,
		&row.SignedOutAt, &row.HostedDomain, &row.ConfirmTriedAt, &row.OutlivingCheckedAt); err != nil {
		t.Fatalf("read the people row of %s: %v", email, err)
	}
	return row
}

func (r peopleRow) held() bool {
	return r.HeldSince != nil && r.HeldSince.After(r.SignedInAt)
}

func (r peopleRow) signedOut() bool {
	return r.SignedOutAt != nil && r.SignedOutAt.After(r.SignedInAt)
}

func within(at *time.Time, before, after time.Time) bool {
	return at != nil && !at.Before(before) && !at.After(after)
}

func readMembership(t *testing.T, people *PgPeopleStore, email string) auth.PersonMembership {
	t.Helper()
	membership, found, err := people.Membership(context.Background(), email)
	if err != nil || !found {
		t.Fatalf("membership of %s: found=%t err=%v", email, found, err)
	}
	return membership
}

func signInSubject(t *testing.T, people *PgPeopleStore, email, subject, refreshToken, hostedDomain string, outlives auth.SignInOutlivingAsk) bool {
	t.Helper()
	held, err := people.SignInSubject(context.Background(), email, subject, refreshToken, "", hostedDomain, outlives)
	if err != nil {
		t.Fatalf("sign %s in under %s: %v", email, subject, err)
	}
	return held
}

func ageConfirmation(t *testing.T, database *store.Store, email string, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - $2::bigint * interval '1 microsecond' where email = $1`, email, age.Microseconds()); err != nil {
		t.Fatalf("age the confirmation of %s by %s: %v", email, age, err)
	}
}

func TestEndSubjectWritesOnlyForTheTokenTheRefreshRead(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	const ada = "ada@example.com"

	signInSubject(t, people, ada, "subject-ada", "refresh-1", "example.com", nil)
	read := readMembership(t, people, ada)
	if read.TokenRead == "" || read.TokenRead == "refresh-1" {
		t.Fatalf("the refresh's read of ada carries token %q, want the sealed value the row holds", read.TokenRead)
	}
	signInSubject(t, people, ada, "subject-ada", "refresh-2", "example.com", nil)
	generation, err := sessions.EnsureSession(ctx, ada)
	if err != nil {
		t.Fatal(err)
	}

	ended, err := people.EndJudged(ctx, ada, read, auth.EndHold)
	if err != nil {
		t.Fatal(err)
	}
	if row := readPeopleRow(t, database, ada); row.held() {
		t.Fatalf("ada is held by Google's refusal of the token a refresh read before she signed in again: held_since %s, signed_in_at %s", row.HeldSince, row.SignedInAt)
	}
	if ended {
		t.Fatal("Google's refusal of the token a refresh read before ada signed in again ended her sign-in, want nothing written")
	}
	if got := readMembership(t, people, ada); got.RefreshToken != "refresh-2" || got.Held {
		t.Fatalf("ada after the stale refusal = %#v, want her new sign-in's refresh-2, not held", got)
	}
	if got, _ := sessionGeneration(t, sessions, ada); got != generation {
		t.Fatalf("the stale refusal ended ada's sessions: generation %d, want %d", got, generation)
	}

	ageConfirmation(t, database, ada, 90*time.Minute)
	wrote, err := people.ConfirmJudged(ctx, ada, read, "refresh-stale", "stale.example")
	if err != nil || wrote {
		t.Fatalf("a confirmation of the token read before ada signed in again: wrote %t, err %v; want nothing written", wrote, err)
	}
	if got := readMembership(t, people, ada); got.RefreshToken != "refresh-2" || got.ConfirmedAge < 90*time.Minute || got.HostedDomain != "example.com" {
		t.Fatalf("ada after the stale confirmation = %#v, want refresh-2 confirmed ninety minutes ago with example.com, as her sign-in left it", got)
	}

	current := readMembership(t, people, ada)
	before := databaseNow(t, database.Pool)
	wrote, err = people.ConfirmJudged(ctx, ada, current, "refresh-3", "example.org")
	if err != nil || !wrote {
		t.Fatalf("a confirmation of the token the row holds: wrote %t, err %v; want it written", wrote, err)
	}
	got := readMembership(t, people, ada)
	after := databaseNow(t, database.Pool)
	if got.RefreshToken != "refresh-3" || got.HostedDomain != "example.org" || !confirmedBetween(got, 0, before, after) {
		t.Fatalf("ada after the confirmation = %#v, want refresh-3 confirmed now with example.org", got)
	}
	if !got.SignedInAt.Equal(current.SignedInAt) || got.Subject != current.Subject {
		t.Fatal("a confirmation that rotates the token must leave the sign-in and account unchanged")
	}
	if ended, err := people.EndJudged(ctx, ada, current, auth.EndHold); err != nil || ended {
		t.Fatalf("a refusal of the token from before rotation: ended %t, err %v; want nothing written", ended, err)
	}
	if wrote, err := people.ConfirmJudged(ctx, ada, current, "refresh-stale", "stale.example"); err != nil || wrote {
		t.Fatalf("a confirmation of the token from before rotation: wrote %t, err %v; want nothing written", wrote, err)
	}
	if ended, err := people.EndJudged(ctx, ada, got, auth.EndHold); err != nil || !ended {
		t.Fatalf("Google's refusal of the token the row holds: ended %t, err %v; want ada held", ended, err)
	}
	if row := readPeopleRow(t, database, ada); !row.held() {
		t.Fatalf("ada after Google refused the token the row holds: held_since %v, signed_in_at %s; want held", row.HeldSince, row.SignedInAt)
	}
}

// A sign-in of the same account that stores the same refresh token is still a newer sign-in: a
// refresh that read the row before it confirms nothing and ends nothing, in any mode, and the newer
// sign-in keeps its token, hosted domain, hold and sessions.
func TestJudgedWritesLeaveANewerSignInWithTheSameToken(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	for _, tc := range []struct {
		name  string
		email string
		write func(email string, read auth.PersonMembership) (bool, error)
	}{
		{"a confirmation", "confirm@example.com", func(email string, read auth.PersonMembership) (bool, error) {
			return people.ConfirmJudged(ctx, email, read, "refresh-late", "late.example")
		}},
		{"an end that holds", "hold@example.com", func(email string, read auth.PersonMembership) (bool, error) {
			return people.EndJudged(ctx, email, read, auth.EndHold)
		}},
		{"an end that forgets", "forget@example.com", func(email string, read auth.PersonMembership) (bool, error) {
			return people.EndJudged(ctx, email, read, auth.EndForget)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signInSubject(t, people, tc.email, "subject-ada", "refresh-1", "example.com", nil)
			read := readMembership(t, people, tc.email)
			signInSubject(t, people, tc.email, "subject-ada", "refresh-1", "example.org", nil)
			generation, err := sessions.EnsureSession(ctx, tc.email)
			if err != nil {
				t.Fatal(err)
			}
			newer := readPeopleRow(t, database, tc.email)
			if !newer.SignedInAt.After(read.SignedInAt) {
				t.Fatalf("the second sign-in wrote signed_in_at %s, want later than the first's %s", newer.SignedInAt, read.SignedInAt)
			}
			if got := readMembership(t, people, tc.email); got.RefreshToken != read.RefreshToken || got.Subject != read.Subject {
				t.Fatalf("the second sign-in holds %#v, want the refresh token and the account the refresh read", got)
			}
			wrote, err := tc.write(tc.email, read)
			if err != nil || wrote {
				t.Errorf("%s of the sign-in the refresh read: wrote %t, err %v; want nothing written", tc.name, wrote, err)
			}
			if row := readPeopleRow(t, database, tc.email); !reflect.DeepEqual(row, newer) {
				t.Errorf("%s of the sign-in the refresh read changed the newer sign-in's row to %+v, want %+v", tc.name, row, newer)
			}
			if got, _ := sessionGeneration(t, sessions, tc.email); got != generation {
				t.Errorf("%s of the sign-in the refresh read moved the session generation from %d to %d", tc.name, generation, got)
			}
		})
	}
}

func TestEndJudgedEndsInEachMode(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	for _, tc := range []struct {
		name  string
		email string
		mode  auth.EndMode
	}{
		{"forget", "forget@example.com", auth.EndForget},
		{"hold", "hold@example.com", auth.EndHold},
		{"keep", "keep@example.com", auth.EndKeep},
	} {
		signInSubject(t, people, tc.email, "subject-1", "refresh-1", "example.com", nil)
		generation, err := sessions.EnsureSession(ctx, tc.email)
		if err != nil {
			t.Fatal(err)
		}
		ageConfirmation(t, database, tc.email, 90*time.Minute)
		read := readMembership(t, people, tc.email)
		stored := readPeopleRow(t, database, tc.email).RefreshToken
		before := databaseNow(t, database.Pool)
		ended, err := people.EndJudged(ctx, tc.email, read, tc.mode)
		after := databaseNow(t, database.Pool)
		if err != nil || !ended {
			t.Fatalf("%s: ended %t, err %v; want ended", tc.name, ended, err)
		}
		if got, _ := sessionGeneration(t, sessions, tc.email); got != generation+1 {
			t.Errorf("%s: generation %d, want %d: every browser session ends", tc.name, got, generation+1)
		}
		row := readPeopleRow(t, database, tc.email)
		membership := readMembership(t, people, tc.email)
		var noteAt *time.Time
		if tc.mode == auth.EndHold {
			noteAt = row.HeldSince
		}
		checkHeldNote(t, database, tc.email, noteAt)
		switch tc.mode {
		case auth.EndForget:
			if row.RefreshToken != nil || row.ConfirmedAt != nil || row.HeldSince != nil || row.SignedOutAt != nil || membership.Held || membership.SignedOut {
				t.Errorf("forget: %#v, membership %#v; want token and confirmation forgotten, no hold, no sign-out", row, membership)
			}
		case auth.EndHold:
			if row.RefreshToken != nil || row.ConfirmedAt != nil || !within(row.HeldSince, before, after) || !row.held() || row.SignedOutAt != nil || !membership.Held {
				t.Errorf("hold: %#v, membership %#v; want token and confirmation forgotten, held_since between %s and %s and after signed_in_at", row, membership, before, after)
			}
		case auth.EndKeep:
			if row.RefreshToken == nil || *row.RefreshToken != *stored || !within(row.ConfirmedAt, before, after) || row.SignedOutAt == nil || !row.SignedOutAt.Equal(*row.ConfirmedAt) || row.HeldSince != nil {
				t.Errorf("keep: %#v; want the token kept, and the confirmation and the sign-out both dated between %s and %s, no hold", row, before, after)
			}
			if membership.RefreshToken != "refresh-1" || !membership.Confirmed || membership.ConfirmedAge >= 90*time.Minute || !membership.SignedOut || membership.Held {
				t.Errorf("keep: membership %#v; want refresh-1 confirmed now, signed out, not held", membership)
			}
		}
	}
}

func TestSignInThatHoldsTheEarlierAccountQueuesTheSameHold(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := t.Context()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const email = "reissued@example.com"
	signInSubject(t, people, email, "subject-1", "refresh-1", "example.com", nil)
	if held := signInSubject(t, people, email, "subject-2", "refresh-2", "example.com", func(context.Context, pgx.Tx, string) (bool, error) {
		return true, nil
	}); !held {
		t.Fatal("the replaced account had an outliving credential, but its address was not held")
	}
	row := readPeopleRow(t, database, email)
	if !row.held() {
		t.Fatal("a held sign-in has no recorded hold")
	}
	checkHeldNote(t, database, email, row.HeldSince)
	if held := signInSubject(t, people, email, "subject-2", "refresh-3", "example.com", func(context.Context, pgx.Tx, string) (bool, error) {
		return false, nil
	}); held {
		t.Fatal("the same account was held after its credential cleared")
	}
	checkHeldNote(t, database, email, row.HeldSince)
}

func TestAFailedHoldNoteRollsBackTheHoldAndTheSessionEnd(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := t.Context()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	const email = "atomic@example.com"
	signInSubject(t, people, email, "subject-1", "refresh-1", "example.com", nil)
	before := readPeopleRow(t, database, email)
	membership := readMembership(t, people, email)
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table access_losses add constraint test_refuses_hold check (not held)`); err != nil {
		t.Fatal(err)
	}
	ended, err := people.EndJudged(ctx, email, membership, auth.EndHold)
	var refused *pgconn.PgError
	if ended || !errors.As(err, &refused) || refused.ConstraintName != "test_refuses_hold" {
		t.Fatalf("end a sign-in whose hold note could not be saved: ended=%t, err=%v", ended, err)
	}
	if after := readPeopleRow(t, database, email); !reflect.DeepEqual(after, before) {
		t.Fatalf("the failed note changed the person's row: before=%+v, after=%+v", before, after)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation {
		t.Fatalf("the failed note advanced the session generation to %d, want %d", got, generation)
	}
	checkHeldNote(t, database, email, nil)
}

func checkHeldNote(t *testing.T, database *store.Store, email string, want *time.Time) {
	t.Helper()
	var count int
	var held, limited bool
	var project string
	var stamp *time.Time
	err := database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(bool_and(held), false), coalesce(bool_or(limited), false),
		       coalesce(max(project), ''), max(recorded_at)
		from access_losses where person = $1
	`, email).Scan(&count, &held, &limited, &project, &stamp)
	if err != nil {
		t.Fatal(err)
	}
	if want == nil {
		if count != 0 {
			t.Fatalf("%s: got %d access-loss notes without a hold", email, count)
		}
		return
	}
	if count != 1 || !held || limited || project != "" || stamp == nil || !stamp.Equal(*want) {
		t.Fatalf("%s: got %d notes with held=%t limited=%t project=%q recorded_at=%v, want one hold at %s", email, count, held, limited, project, stamp, want)
	}
}

func TestTheSignOutWritesApplyOnlyToTheSignInTheyRead(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const kept, forgot = "kept@example.com", "forgot@example.com"

	for _, email := range []string{kept, forgot} {
		signInSubject(t, people, email, "subject-1", "refresh-1", "example.com", nil)
	}
	staleKept := readMembership(t, people, kept).SignedInAt
	staleForgot := readMembership(t, people, forgot).SignedInAt
	for _, email := range []string{kept, forgot} {
		signInSubject(t, people, email, "subject-1", "refresh-2", "example.com", nil)
	}

	if wrote, err := people.KeepAfterSignOut(ctx, kept, staleKept); err != nil || wrote {
		t.Fatalf("KeepAfterSignOut of a sign-in a later one replaced: wrote %t, err %v; want nothing written", wrote, err)
	}
	if wrote, err := people.ForgetAfterSignOut(ctx, forgot, staleForgot); err != nil || wrote {
		t.Fatalf("ForgetAfterSignOut of a sign-in a later one replaced: wrote %t, err %v; want nothing written", wrote, err)
	}
	for _, email := range []string{kept, forgot} {
		if got := readMembership(t, people, email); got.RefreshToken != "refresh-2" || got.SignedOut {
			t.Fatalf("%s after a sign-out of an earlier sign-in = %#v, want the later sign-in's refresh-2, not signed out", email, got)
		}
	}

	read := readMembership(t, people, kept)
	confirmedAt := readPeopleRow(t, database, kept).ConfirmedAt
	before := databaseNow(t, database.Pool)
	if wrote, err := people.KeepAfterSignOut(ctx, kept, read.SignedInAt); err != nil || !wrote {
		t.Fatalf("KeepAfterSignOut of the sign-in the row holds: wrote %t, err %v; want written", wrote, err)
	}
	after := databaseNow(t, database.Pool)
	row := readPeopleRow(t, database, kept)
	if row.RefreshToken == nil || !row.ConfirmedAt.Equal(*confirmedAt) || !within(row.SignedOutAt, before, after) || !row.signedOut() || row.HeldSince != nil {
		t.Fatalf("after a sign-out that keeps the token: %#v; want the token and confirmation kept, signed_out_at between %s and %s, no hold", row, before, after)
	}
	if got := readMembership(t, people, kept); got.RefreshToken != "refresh-2" || !got.SignedOut || got.Held {
		t.Fatalf("membership after a sign-out that keeps the token = %#v, want refresh-2 kept and signed out", got)
	}

	if wrote, err := people.ForgetAfterSignOut(ctx, forgot, readMembership(t, people, forgot).SignedInAt); err != nil || !wrote {
		t.Fatalf("ForgetAfterSignOut of the sign-in the row holds: wrote %t, err %v; want written", wrote, err)
	}
	if row := readPeopleRow(t, database, forgot); row.RefreshToken != nil || row.ConfirmedAt != nil || row.HeldSince != nil {
		t.Fatalf("after a sign-out that forgets the token: %#v; want token and confirmation forgotten, no hold", row)
	}

	signInSubject(t, people, kept, "subject-1", "refresh-3", "example.com", nil)
	if row := readPeopleRow(t, database, kept); row.SignedOutAt != nil {
		t.Fatalf("a sign-in after a sign-out left signed_out_at %s", row.SignedOutAt)
	}
}

func TestASignInRecordsItsHostedDomainAndReleasesAHold(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const ada = "ada@example.com"
	principal := auth.Principal{Issuer: "https://accounts.google.example", Subject: "subject-ada"}

	if _, held, err := people.SignInSubjectPrincipal(ctx, ada, "subject-ada", "refresh-1", "", "example.com", nil, principal); err != nil || held {
		t.Fatalf("ada's first verified sign-in: held %t, err %v", held, err)
	}
	if row := readPeopleRow(t, database, ada); row.HostedDomain == nil || *row.HostedDomain != "example.com" {
		t.Fatalf("hosted_domain after a verified sign-in with hd example.com = %v", row.HostedDomain)
	}
	if ended, err := people.EndJudged(ctx, ada, readMembership(t, people, ada), auth.EndHold); err != nil || !ended {
		t.Fatalf("hold ada: ended %t, err %v", ended, err)
	}
	if !readMembership(t, people, ada).Held {
		t.Fatal("ada is not held after Google refused her")
	}
	if _, held, err := people.SignInSubjectPrincipal(ctx, ada, "subject-ada", "refresh-2", "", "", nil, principal); err != nil || held {
		t.Fatalf("ada signs in again: held %t, err %v", held, err)
	}
	row := readPeopleRow(t, database, ada)
	if row.HeldSince != nil || row.HeldEarlierSub != nil || row.SignedOutAt != nil || row.HostedDomain != nil {
		t.Fatalf("after ada signs in again with no hd: %#v; want no hold, no sign-out and no hosted domain", row)
	}

	if wrote, err := people.KeepAfterSignOut(ctx, ada, readMembership(t, people, ada).SignedInAt); err != nil || !wrote {
		t.Fatalf("sign ada out: wrote %t, err %v", wrote, err)
	}
	if held := signInSubject(t, people, ada, "subject-ada", "refresh-3", "example.com", nil); held {
		t.Fatal("ada's sign-in after a sign-out was held")
	}
	if got := readMembership(t, people, ada); got.SignedOut || got.Held || got.HostedDomain != "example.com" {
		t.Fatalf("after SignInSubject following a sign-out: %#v; want signed in, not held, example.com", got)
	}

	const pooled = "pooled@example.com"
	if _, err := people.SignInPrincipal(ctx, pooled, "refresh-1", "", "pool.example", auth.Principal{Issuer: "https://pool.example", Subject: "pool-subject"}); err != nil {
		t.Fatalf("a pool's verified sign-in: %v", err)
	}
	if got := readMembership(t, people, pooled); got.HostedDomain != "pool.example" {
		t.Fatalf("hosted_domain after a pool's verified sign-in = %q, want pool.example", got.HostedDomain)
	}
}

type outlivingAsks struct {
	database *store.Store

	mu     sync.Mutex
	asked  []string
	locked []bool
}

func (a *outlivingAsks) answering(answer bool, err error) auth.SignInOutlivingAsk {
	return func(ctx context.Context, _ pgx.Tx, email string) (bool, error) {
		var pgErr *pgconn.PgError
		_, lockErr := a.database.Pool.Exec(ctx, `select 1 from people where email = $1 for update nowait`, email)
		a.mu.Lock()
		a.asked = append(a.asked, email)
		a.locked = append(a.locked, errors.As(lockErr, &pgErr) && pgErr.Code == "55P03")
		a.mu.Unlock()
		return answer, err
	}
}

func (a *outlivingAsks) calls() ([]string, []bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked), slices.Clone(a.locked)
}

func TestASignInOfAnotherAccountAsksWhileItHoldsTheRow(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	asks := &outlivingAsks{database: database}
	const address = "address@example.com"
	principalOf := func(subject string) auth.Principal {
		return auth.Principal{Issuer: "https://accounts.google.example", Subject: subject}
	}
	signInVerified := func(subject, refreshToken string, outlives auth.SignInOutlivingAsk) bool {
		t.Helper()
		_, held, err := people.SignInSubjectPrincipal(ctx, address, subject, refreshToken, "", "example.com", outlives, principalOf(subject))
		if err != nil {
			t.Fatalf("verified sign-in of %s: %v", subject, err)
		}
		return held
	}
	answersYes := asks.answering(true, nil)

	if signInVerified("subject-a", "refresh-a1", answersYes) || signInVerified("subject-a", "refresh-a2", answersYes) {
		t.Fatal("a first sign-in or the row's own account's sign-in recorded a hold")
	}
	if asked, _ := asks.calls(); len(asked) != 0 {
		t.Fatalf("a first sign-in or the row's own account's sign-in asked about %v", asked)
	}
	generation, err := sessions.EnsureSession(ctx, address)
	if err != nil {
		t.Fatal(err)
	}

	if !signInVerified("subject-b", "refresh-b1", asks.answering(true, nil)) {
		t.Fatal("another account's sign-in while the address's access lasts recorded no hold")
	}
	asked, locked := asks.calls()
	if !slices.Equal(asked, []string{address}) || !locked[0] {
		t.Fatalf("another account's sign-in asked about %v with the row locked %v; want one question about %s while it held the row", asked, locked, address)
	}
	row := readPeopleRow(t, database, address)
	if !row.held() || row.HeldEarlierSub == nil || *row.HeldEarlierSub != "subject-a" {
		t.Fatalf("after B's held sign-in: %#v; want held_since after signed_in_at and the earlier account subject-a", row)
	}
	membership := readMembership(t, people, address)
	if membership.Subject != "subject-b" || membership.RefreshToken != "refresh-b1" || !membership.Held || membership.HeldEarlierSub != "subject-a" {
		t.Fatalf("membership after B's held sign-in = %#v, want B's subject and token, held for subject-a", membership)
	}
	if got, _ := sessionGeneration(t, sessions, address); got != generation+1 {
		t.Fatalf("B's sign-in left the generation at %d, want %d: A's browser sessions end", got, generation+1)
	}

	if ended, err := people.EndJudged(ctx, address, membership, auth.EndHold); err != nil || !ended {
		t.Fatalf("Google refuses B: ended %t, err %v", ended, err)
	}
	if row := readPeopleRow(t, database, address); !row.held() || row.HeldEarlierSub == nil || *row.HeldEarlierSub != "subject-a" {
		t.Fatalf("after Google refused B: %#v; want still held for subject-a", row)
	}

	if !signInVerified("subject-b", "refresh-b2", asks.answering(true, nil)) {
		t.Fatal("B's later sign-in while A's access lasts released the hold")
	}
	if !signInVerified("subject-c", "refresh-c1", asks.answering(false, errors.New("the broker cannot be asked"))) {
		t.Fatal("a sign-in whose question failed recorded no hold")
	}
	if row := readPeopleRow(t, database, address); row.HeldEarlierSub == nil || *row.HeldEarlierSub != "subject-a" {
		t.Fatalf("after C's sign-in over a standing hold: held_earlier_sub %v, want the one already recorded, subject-a", row.HeldEarlierSub)
	}
	if asked, locked := asks.calls(); len(asked) != 3 || !locked[1] || !locked[2] {
		t.Fatalf("questions %v with the row locked %v; want B's later sign-in and C's each to ask while holding the row", asked, locked)
	}

	if signInVerified("subject-c", "refresh-c2", asks.answering(false, nil)) {
		t.Fatal("C's sign-in once the address has no access that outlives the browser recorded a hold")
	}
	if row := readPeopleRow(t, database, address); row.HeldSince != nil || row.HeldEarlierSub != nil {
		t.Fatalf("after C's sign-in with no earlier access left: %#v; want the hold released", row)
	}

	if held := signInSubject(t, people, address, "subject-d", "refresh-d1", "example.com", asks.answering(true, nil)); !held {
		t.Fatal("SignInSubject of another account recorded no hold")
	}
	if asked, locked := asks.calls(); len(asked) != 5 || !locked[4] {
		t.Fatalf("questions %v with the row locked %v; want SignInSubject of another account to ask while holding the row", asked, locked)
	}
	if held := signInSubject(t, people, address, "subject-e", "refresh-e1", "example.com", nil); held {
		t.Fatal("a sign-in with no question recorded a hold")
	}

	const recorded = "recorded@example.com"
	if err := people.Record(ctx, recorded); err != nil {
		t.Fatal(err)
	}
	if held := signInSubject(t, people, recorded, "subject-r", "refresh-r1", "example.com", answersYes); held {
		t.Fatal("the first Google sign-in to a row that records no Google account recorded a hold")
	}
	if asked, _ := asks.calls(); len(asked) != 5 {
		t.Fatalf("the first Google sign-in to a row that records no Google account asked: %v", asked)
	}
}

func TestClaimOverdueConfirmationTakesEachDueRowOnceLongestDueFirst(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	stage := func(email string, confirmed, tried time.Duration) {
		t.Helper()
		signInSubject(t, people, email, "subject-"+email, "refresh", "example.com", nil)
		ageConfirmation(t, database, email, confirmed)
		if tried > 0 {
			if _, err := database.Pool.Exec(ctx, `update people set confirm_tried_at = now() - $2::bigint * interval '1 microsecond' where email = $1`, email, tried.Microseconds()); err != nil {
				t.Fatal(err)
			}
		}
	}
	stage("three-hours@example.com", 3*time.Hour, 0)
	stage("two-hours@example.com", 2*time.Hour, 0)
	stage("fresh@example.com", 30*time.Minute, 0)
	stage("tried-lately@example.com", 3*time.Hour, 10*time.Minute)
	stage("tried-earlier@example.com", 5*time.Hour, 90*time.Minute)
	if err := people.Record(ctx, "no-token@example.com"); err != nil {
		t.Fatal(err)
	}

	var claimed []string
	before := databaseNow(t, database.Pool)
	for {
		claim, ok, err := people.ClaimOverdueConfirmation(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		claimed = append(claimed, claim.Email)
		if len(claimed) > 10 {
			t.Fatalf("the claims never ran out: %v", claimed)
		}
	}
	after := databaseNow(t, database.Pool)
	if want := []string{"three-hours@example.com", "two-hours@example.com", "tried-earlier@example.com"}; !slices.Equal(claimed, want) {
		t.Fatalf("claimed %v, want %v: each due row once, longest due first", claimed, want)
	}
	if row := readPeopleRow(t, database, "three-hours@example.com"); !within(row.ConfirmTriedAt, before, after) {
		t.Fatalf("the claim dated confirm_tried_at %v, want between %s and %s", row.ConfirmTriedAt, before, after)
	}

	for _, email := range []string{"three-hours@example.com", "two-hours@example.com"} {
		if _, err := database.Pool.Exec(ctx, `update people set confirm_tried_at = null, confirmed_at = now() - interval '3 hours' where email = $1`, email); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from people where email = 'three-hours@example.com' for update`); err != nil {
		t.Fatal(err)
	}
	beside := answersBesideTheHolder(t, database, func() overdueClaim {
		claim, ok, err := people.ClaimOverdueConfirmation(ctx, time.Hour)
		return overdueClaim{claim.Email, ok, err}
	})
	if beside.err != nil || !beside.ok || beside.email != "two-hours@example.com" {
		t.Fatalf("a claim while another holds the longest due row = %+v; want two-hours@example.com, the row it does not hold", beside)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var due []string
	for i := range 8 {
		email := "due-" + string(rune('a'+i)) + "@example.com"
		stage(email, 2*time.Hour, 0)
		due = append(due, email)
	}
	results := make(chan string, len(due)+1)
	var claimers sync.WaitGroup
	for range len(due) + 1 {
		claimers.Go(func() {
			claim, ok, err := people.ClaimOverdueConfirmation(ctx, time.Hour)
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				results <- claim.Email
			}
		})
	}
	testwait.Returns(t, "every concurrent claim to return", claimers.Wait)
	close(results)
	seen := map[string]bool{}
	for email := range results {
		if seen[email] {
			t.Fatalf("two concurrent claimers took %s", email)
		}
		seen[email] = true
	}
}

func TestReleaseOverdueConfirmationDoesNotUndoANewerClaim(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := t.Context()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const email = "overdue@example.com"
	signInSubject(t, people, email, "subject-overdue", "refresh", "example.com", nil)
	ageConfirmation(t, database, email, 3*time.Hour)
	first, ok, err := people.ClaimOverdueConfirmation(ctx, time.Hour)
	if err != nil || !ok {
		t.Fatalf("take the first claim: ok=%t, error=%v", ok, err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set confirm_tried_at = now() - interval '2 hours' where email = $1`, email); err != nil {
		t.Fatal(err)
	}
	newer, ok, err := people.ClaimOverdueConfirmation(ctx, time.Hour)
	if err != nil || !ok || !newer.TriedAt.After(first.TriedAt) {
		t.Fatalf("take the newer claim: first=%v, newer=%v, ok=%t, error=%v", first.TriedAt, newer.TriedAt, ok, err)
	}
	if err := people.ReleaseOverdueConfirmation(ctx, first); err != nil {
		t.Fatal(err)
	}
	if got := readPeopleRow(t, database, email).ConfirmTriedAt; got == nil || !got.Equal(newer.TriedAt) {
		t.Fatalf("releasing the older claim changed the newer attempt from %v to %v", newer.TriedAt, got)
	}
}

func TestReleaseWaitsForAnUncommittedClaim(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	for _, col := range []string{"outliving_checked_at", "confirm_tried_at"} {
		t.Run(col, func(t *testing.T) {
			database := storetest.Open(t)
			pool := database.Pool
			ctx := testwait.Context(t)
			people := NewPgPeopleStore(pool, testSigningKey(), nil)
			const person = "pending-commit@example.com"
			signInSubject(t, people, person, "subject-pending", "refresh", "example.com", nil)
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var stamp time.Time
			if err := tx.QueryRow(ctx, `update people set `+col+` = now() where email = $1 returning `+col, person).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if col == "outliving_checked_at" {
					done <- people.ReleaseSignedOutHolder(ctx, auth.SignedOutClaim{Email: person, CheckedAt: stamp})
				} else {
					done <- people.ReleaseOverdueConfirmation(ctx, auth.ConfirmationClaim{Email: person, TriedAt: stamp})
				}
			}()
			testwait.Until(t, "the release to wait on the stamp or incorrectly skip it", func() (struct{}, bool) {
				select {
				case err := <-done:
					done <- err
					return struct{}{}, true
				default:
				}
				var waiting bool
				err := pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and query like $1)`, "%set "+col+" = case when%").Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return struct{}{}, waiting
			})
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the release to finish", (<-chan error)(done)); err != nil {
				t.Fatal(err)
			}
			var got *time.Time
			if err := pool.QueryRow(ctx, `select `+col+` from people where email = $1`, person).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != nil {
				t.Fatalf("the stamp remained after the release and commit: %v", got)
			}
		})
	}
}

func TestClaimSignedOutHolderTakesTheLongestUncheckedSignedOutRowFirst(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	signOut := func(email string, checked time.Duration) {
		t.Helper()
		signInSubject(t, people, email, "subject-"+email, "refresh", "example.com", nil)
		if wrote, err := people.KeepAfterSignOut(ctx, email, readMembership(t, people, email).SignedInAt); err != nil || !wrote {
			t.Fatalf("sign %s out: wrote %t, err %v", email, wrote, err)
		}
		if checked > 0 {
			if _, err := database.Pool.Exec(ctx, `update people set outliving_checked_at = now() - $2::bigint * interval '1 microsecond' where email = $1`, email, checked.Microseconds()); err != nil {
				t.Fatal(err)
			}
		}
	}
	signOut("never-checked@example.com", 0)
	signOut("checked-three-hours@example.com", 3*time.Hour)
	signOut("checked-two-hours@example.com", 2*time.Hour)
	signOut("checked-lately@example.com", 10*time.Minute)
	signOut("forgotten@example.com", 0)
	if wrote, err := people.ForgetAfterSignOut(ctx, "forgotten@example.com", readMembership(t, people, "forgotten@example.com").SignedInAt); err != nil || !wrote {
		t.Fatalf("forget: wrote %t, err %v", wrote, err)
	}
	signInSubject(t, people, "signed-in@example.com", "subject-in", "refresh", "example.com", nil)

	want := readPeopleRow(t, database, "never-checked@example.com")
	var claimed []string
	before := databaseNow(t, database.Pool)
	for {
		claim, ok, err := people.ClaimSignedOutHolder(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		if claim.Email == "never-checked@example.com" && (!claim.SignedOutAt.Equal(*want.SignedOutAt) || !claim.SignedInAt.Equal(want.SignedInAt)) {
			t.Fatalf("the claim of never-checked answered signed out %s, signed in %s; want %s and %s", claim.SignedOutAt, claim.SignedInAt, want.SignedOutAt, want.SignedInAt)
		}
		claimed = append(claimed, claim.Email)
		if len(claimed) > 10 {
			t.Fatalf("the claims never ran out: %v", claimed)
		}
	}
	after := databaseNow(t, database.Pool)
	if want := []string{"never-checked@example.com", "checked-three-hours@example.com", "checked-two-hours@example.com"}; !slices.Equal(claimed, want) {
		t.Fatalf("claimed %v, want %v", claimed, want)
	}
	if row := readPeopleRow(t, database, "never-checked@example.com"); !within(row.OutlivingCheckedAt, before, after) {
		t.Fatalf("the claim dated outliving_checked_at %v, want between %s and %s", row.OutlivingCheckedAt, before, after)
	}

	for _, email := range []string{"never-checked@example.com", "checked-three-hours@example.com"} {
		if _, err := database.Pool.Exec(ctx, `update people set outliving_checked_at = null where email = $1`, email); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from people where email = 'checked-three-hours@example.com' for update`); err != nil {
		t.Fatal(err)
	}
	beside := answersBesideTheHolder(t, database, func() overdueClaim {
		claim, ok, err := people.ClaimSignedOutHolder(ctx, time.Hour)
		return overdueClaim{claim.Email, ok, err}
	})
	if beside.err != nil || !beside.ok || beside.email != "never-checked@example.com" {
		t.Fatalf("a claim while another holds the first row by address, checked-three-hours = %+v; want never-checked@example.com, the row it does not hold", beside)
	}
}

type overdueClaim struct {
	email string
	ok    bool
	err   error
}

func answersBesideTheHolder(t *testing.T, database *store.Store, claim func() overdueClaim) overdueClaim {
	t.Helper()
	answered := make(chan overdueClaim, 1)
	go func() { answered <- claim() }()
	return testwait.Until(t, "the claim to answer beside the row the test holds", func() (overdueClaim, bool) {
		select {
		case got := <-answered:
			return got, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			t.Fatal("the claim waited on the row another transaction holds, want that row skipped")
		}
		return overdueClaim{}, false
	})
}

func TestForgetSignedOutForgetsOnlyTheSignOutItRead(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const email = "person@example.com"
	signOut := func(refreshToken string) peopleRow {
		t.Helper()
		signInSubject(t, people, email, "subject-1", refreshToken, "example.com", nil)
		if wrote, err := people.KeepAfterSignOut(ctx, email, readMembership(t, people, email).SignedInAt); err != nil || !wrote {
			t.Fatalf("sign out: wrote %t, err %v", wrote, err)
		}
		return readPeopleRow(t, database, email)
	}

	read := signOut("refresh-1")
	signInSubject(t, people, email, "subject-1", "refresh-2", "example.com", nil)
	if forgot, err := people.ForgetSignedOut(ctx, email, *read.SignedOutAt, read.SignedInAt); err != nil || forgot {
		t.Fatalf("a forget after a sign-in since: forgot %t, err %v; want nothing written", forgot, err)
	}
	if got := readMembership(t, people, email); got.RefreshToken != "refresh-2" {
		t.Fatalf("after a forget of an earlier sign-out: %#v, want refresh-2 kept", got)
	}

	read = signOut("refresh-3")
	if wrote, err := people.KeepAfterSignOut(ctx, email, read.SignedInAt); err != nil || !wrote {
		t.Fatalf("sign out again: wrote %t, err %v", wrote, err)
	}
	if forgot, err := people.ForgetSignedOut(ctx, email, *read.SignedOutAt, read.SignedInAt); err != nil || forgot {
		t.Fatalf("a forget after another sign-out since: forgot %t, err %v; want nothing written", forgot, err)
	}

	read = readPeopleRow(t, database, email)
	if forgot, err := people.ForgetSignedOut(ctx, email, *read.SignedOutAt, read.SignedInAt); err != nil || !forgot {
		t.Fatalf("a forget of the sign-out the row holds: forgot %t, err %v; want written", forgot, err)
	}
	if row := readPeopleRow(t, database, email); row.RefreshToken != nil || row.ConfirmedAt != nil {
		t.Fatalf("after the forget: %#v; want token and confirmation forgotten", row)
	}
}

func TestBootPeopleCountsEachRowAndTheDomainsFullMembersRecord(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	otherKey := NewPgPeopleStore(database.Pool, auth.SingleSigningKey("another-signing-key"), nil)

	signInSubject(t, people, "full-a@example.com", "subject-1", "refresh", "a.example", nil)
	signInSubject(t, people, "full-a2@example.com", "subject-2", "refresh", "a.example", nil)
	signInSubject(t, people, "full-b@example.com", "subject-3", "refresh", "b.example", nil)
	signInSubject(t, people, "no-domain@example.com", "subject-4", "refresh", "", nil)
	signInSubject(t, people, "restricted@outside.example", "subject-5", "refresh", "outside.example", nil)
	if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'restricted' where email = 'restricted@outside.example'`); err != nil {
		t.Fatal(err)
	}
	if _, err := otherKey.SignInSubject(ctx, "unopenable@example.com", "subject-6", "refresh", "", "c.example", nil); err != nil {
		t.Fatal(err)
	}
	signInSubject(t, people, "held@example.com", "subject-7", "refresh", "", nil)
	if ended, err := people.EndJudged(ctx, "held@example.com", readMembership(t, people, "held@example.com"), auth.EndHold); err != nil || !ended {
		t.Fatalf("hold: ended %t, err %v", ended, err)
	}
	signInSubject(t, people, "forgotten@example.com", "subject-8", "refresh", "", nil)
	if ended, err := people.EndJudged(ctx, "forgotten@example.com", readMembership(t, people, "forgotten@example.com"), auth.EndForget); err != nil || !ended {
		t.Fatalf("forget: ended %t, err %v", ended, err)
	}
	signInSubject(t, people, "another-account@example.com", "subject-9", "refresh", "a.example", nil)
	signInSubject(t, people, "another-account@example.com", "subject-10", "refresh", "a.example", func(context.Context, pgx.Tx, string) (bool, error) { return true, nil })
	if err := people.Record(ctx, "recorded@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := people.SignIn(ctx, "pooled@example.com", "refresh", ""); err != nil {
		t.Fatal(err)
	}

	got, err := people.BootPeople(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := BootPeople{Checkable: 7, Held: 2, Uncheckable: 3, FullMemberDomains: []string{"a.example", "b.example", "c.example"}}
	if got.Checkable != want.Checkable || got.Held != want.Held || got.Uncheckable != want.Uncheckable || !slices.Equal(got.FullMemberDomains, want.FullMemberDomains) {
		t.Fatalf("BootPeople = %#v, want %#v", got, want)
	}

	forgot, err := ForgetHostedDomains(ctx, database.Pool)
	if err != nil || forgot != 6 {
		t.Fatalf("ForgetHostedDomains = %d, %v; want the six rows that record a domain", forgot, err)
	}
	if got, err := people.BootPeople(ctx); err != nil || len(got.FullMemberDomains) != 0 {
		t.Fatalf("BootPeople after the domains are forgotten = %#v, %v; want no domain", got, err)
	}
	if forgot, err := ForgetHostedDomains(ctx, database.Pool); err != nil || forgot != 0 {
		t.Fatalf("a second ForgetHostedDomains = %d, %v; want 0", forgot, err)
	}
}

func waitBlocked[T any](t *testing.T, database *store.Store, what string, done <-chan T) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return waiting, true
		}
		select {
		case <-done:
			t.Fatalf("%s: it finished without waiting", what)
		default:
		}
		return waiting, false
	})
}

func TestLockForShareOrdersAMintAndAnotherAccountsSignIn(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const address = "address@example.com"
	signInSubject(t, people, address, "subject-a", "refresh-a", "example.com", nil)

	mint, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer mint.Rollback(ctx)
	locked, err := people.LockForShare(ctx, mint, address)
	if err != nil || locked.Subject != "subject-a" || locked.Held {
		t.Fatalf("LockForShare before another account signs in = %#v, %v; want subject-a, not held", locked, err)
	}
	var askedBeforeTheMintCommitted bool
	var asked sync.Mutex
	committed := false
	signedIn := make(chan error, 1)
	go func() {
		_, err := people.SignInSubject(ctx, address, "subject-b", "refresh-b", "", "example.com", func(context.Context, pgx.Tx, string) (bool, error) {
			asked.Lock()
			askedBeforeTheMintCommitted = !committed
			asked.Unlock()
			return true, nil
		})
		signedIn <- err
	}()
	waitBlocked(t, database, "B's sign-in to wait on the mint's share of the row", signedIn)
	asked.Lock()
	committed = true
	asked.Unlock()
	if err := mint.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "B's sign-in once the mint committed", signedIn); err != nil {
		t.Fatal(err)
	}
	if askedBeforeTheMintCommitted {
		t.Fatal("B's sign-in asked its question while a mint held the row for share")
	}

	release := make(chan struct{})
	asking := make(chan struct{})
	signedIn = make(chan error, 1)
	go func() {
		_, err := people.SignInSubject(ctx, address, "subject-b", "refresh-b2", "", "example.com", func(context.Context, pgx.Tx, string) (bool, error) {
			close(asking)
			<-release
			return true, nil
		})
		signedIn <- err
	}()
	testwait.Receive(t, "B's next sign-in to ask its question", asking)
	read := make(chan auth.PersonMembership, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			close(read)
			return
		}
		defer tx.Rollback(ctx)
		membership, err := people.LockForShare(ctx, tx, address)
		if err != nil {
			t.Error(err)
			close(read)
			return
		}
		read <- membership
	}()
	waitBlocked(t, database, "a mint to wait on the sign-in that is asking", read)
	close(release)
	if err := testwait.Receive(t, "B's next sign-in", signedIn); err != nil {
		t.Fatal(err)
	}
	membership := testwait.Receive(t, "the mint's read once the sign-in committed", read)
	if !membership.Held || membership.HeldEarlierSub != "subject-a" || membership.Subject != "subject-b" {
		t.Fatalf("the mint's read after the sign-in it waited on = %#v, want B held for subject-a", membership)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if none, err := people.LockForShare(ctx, tx, "nobody@example.com"); err != nil || none != (auth.PersonMembership{}) {
		t.Fatalf("LockForShare of no row = %#v, %v; want no membership", none, err)
	}
}

func TestMembershipTellsATokenThatDoesNotOpenFromNoToken(t *testing.T) {
	t.Parallel()
	requirePeopleDatabase(t)
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	otherKey := NewPgPeopleStore(database.Pool, auth.SingleSigningKey("another-signing-key"), nil)

	if _, err := otherKey.SignInSubject(ctx, "sealed-elsewhere@example.com", "subject-1", "refresh", "", "example.com", nil); err != nil {
		t.Fatal(err)
	}
	ageConfirmation(t, database, "sealed-elsewhere@example.com", 2*time.Hour)
	if _, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at, sub) values ('plain@example.com', 'plain-token', now(), 'subject-2')`); err != nil {
		t.Fatal(err)
	}
	if err := people.Record(ctx, "recorded@example.com"); err != nil {
		t.Fatal(err)
	}
	signInSubject(t, people, "opens@example.com", "subject-3", "refresh-3", "example.com", nil)

	for _, email := range []string{"sealed-elsewhere@example.com", "plain@example.com"} {
		stored := readPeopleRow(t, database, email)
		got := readMembership(t, people, email)
		if !got.Unopenable || got.TokenRead != *stored.RefreshToken || got.RefreshToken != "" || got.Confirmed {
			t.Errorf("%s: %#v; want a token that does not open, read as stored, no refresh token and no confirmation to serve", email, got)
		}
	}
	if got := readMembership(t, people, "sealed-elsewhere@example.com"); got.ConfirmedAge < 2*time.Hour {
		t.Errorf("the confirmation of a token that does not open aged %s, want at least two hours: the unopenable rule measures from it", got.ConfirmedAge)
	}
	if got := readMembership(t, people, "recorded@example.com"); got.Unopenable || got.TokenRead != "" || got.RefreshToken != "" {
		t.Errorf("a row with no token: %#v; want no token, not one that does not open", got)
	}

	stored := readPeopleRow(t, database, "opens@example.com")
	before := databaseNow(t, database.Pool)
	got := readMembership(t, people, "opens@example.com")
	after := databaseNow(t, database.Pool)
	if got.Unopenable || got.RefreshToken != "refresh-3" || got.TokenRead != *stored.RefreshToken || !got.SignedInAt.Equal(stored.SignedInAt) || got.HostedDomain != "example.com" || !within(&got.ReadAt, before, after) {
		t.Fatalf("a token that opens: %#v; want refresh-3, the sealed value read, signed in at %s, example.com, read between %s and %s", got, stored.SignedInAt, before, after)
	}

	before = databaseNow(t, database.Pool)
	none, found, err := people.Membership(ctx, "nobody@example.com")
	after = databaseNow(t, database.Pool)
	if err != nil || found || !within(&none.ReadAt, before, after) || none != (auth.PersonMembership{ReadAt: none.ReadAt}) {
		t.Fatalf("an address with no row: %#v, found %t, %v; want not found, nothing but the read's time, between %s and %s", none, found, err, before, after)
	}
}
