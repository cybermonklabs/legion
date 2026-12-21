package peoplestore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sign-in epoch counts every write of people.signed_in_at, whoever makes it, and nothing moves
// it back: the insert of a row leaves it at 0; each sign-in, an UPDATE that writes the very
// timestamp the row holds, and an UPDATE that writes the epoch itself each add one; a confirmation,
// an end and a record add nothing.
func TestBrowserPrincipalTheSignInEpochCountsEverySignInWriteAndNeverMovesBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	email := "epoch-" + randomDatabaseSuffix(t) + "@d.example"
	requireEpoch := func(what string, want int64) {
		t.Helper()
		var epoch int64
		if err := database.Pool.QueryRow(ctx, `select signin_epoch from people where email = $1`, email).Scan(&epoch); err != nil {
			t.Fatalf("%s: read the sign-in epoch: %v", what, err)
		}
		if epoch != want {
			t.Fatalf("%s: the sign-in epoch is %d, want %d", what, epoch, want)
		}
	}
	exec := func(what, statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, email); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if err := people.Record(ctx, email); err != nil {
		t.Fatal(err)
	}
	requireEpoch("after the row's insert", 0)
	if err := people.SignIn(ctx, email, "refresh-1", ""); err != nil {
		t.Fatal(err)
	}
	requireEpoch("after a sign-in", 1)
	exec("an update that writes the timestamp the row holds", `update people set signed_in_at = signed_in_at where email = $1`)
	requireEpoch("after an update that writes the timestamp the row holds", 2)
	exec("an update that writes the epoch back to 0", `update people set signin_epoch = 0 where email = $1`)
	requireEpoch("after an update that writes the epoch back to 0", 3)
	if err := people.Confirm(ctx, email, "refresh-2"); err != nil {
		t.Fatal(err)
	}
	if err := people.End(ctx, email); err != nil {
		t.Fatal(err)
	}
	if err := people.Record(ctx, email); err != nil {
		t.Fatal(err)
	}
	requireEpoch("after a confirmation, an end and a record", 3)
	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-3", "", "", nil); err != nil {
		t.Fatal(err)
	}
	requireEpoch("after a domain sign-in", 4)
}

// A principal binding stands until another sign-in writes the address. A verified sign-in of the
// same account keeps the run, so every browser of that account keeps its principal, and leaves the
// sessions alone. A sign-in that binds no principal, as the release before makes, moves the epoch, so
// the binding stands nowhere, and the next verified sign-in of the same account draws a new run,
// so no earlier cookie binds again. A domain sign-in under another account of the address ends the
// address's sessions and draws a new run; another issuer naming the same subject is another account
// too. A principal with no issuer or subject is refused, and a run that is no binding's, or the run
// of another address, binds nothing.
func TestBrowserPrincipalABindingStandsUntilAnotherSignInWritesTheAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	email := "principal-" + randomDatabaseSuffix(t) + "@d.example"
	alice := auth.Principal{Issuer: "https://accounts.google.com", Subject: "subject-1"}
	bound := func(run string) (auth.Principal, bool) {
		t.Helper()
		principal, found, err := people.BoundPrincipal(ctx, email, run)
		if err != nil {
			t.Fatalf("read the binding at run %q: %v", run, err)
		}
		return principal, found
	}
	signIn := func(subject string, principal auth.Principal) string {
		t.Helper()
		run, _, err := people.SignInSubjectPrincipal(ctx, email, subject, "refresh-"+subject, "", "", nil, principal)
		if err != nil || run == "" {
			t.Fatalf("a verified domain sign-in as %+v: run %q, %v", principal, run, err)
		}
		return run
	}

	first := signIn("subject-1", alice)
	if got, found := bound(first); !found || got != alice {
		t.Fatalf("after the first verified sign-in: %+v found=%t, want %+v", got, found, alice)
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if again := signIn("subject-1", alice); again != first {
		t.Fatalf("a second verified sign-in of the same account drew run %s, want the first's %s", again, first)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation {
		t.Fatalf("a second verified sign-in of the same account moved the session generation from %d to %d", generation, got)
	}

	if _, err := people.SignInSubject(ctx, email, "subject-1", "refresh-legacy", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if got, found := bound(first); found {
		t.Fatalf("after a sign-in that binds no principal, run %s still names %+v", first, got)
	}
	third := signIn("subject-1", alice)
	if third == first {
		t.Fatalf("the verified sign-in after one that bound no principal kept run %s, which an earlier cookie carries", first)
	}
	if _, found := bound(first); found {
		t.Fatalf("the verified sign-in after one that bound no principal brought run %s back", first)
	}

	bob := auth.Principal{Issuer: alice.Issuer, Subject: "subject-2"}
	fourth := signIn("subject-2", bob)
	if got, found := bound(fourth); fourth == third || !found || got != bob {
		t.Fatalf("another account's sign-in: run %s (before %s) binds %+v found=%t, want a new run binding %+v", fourth, third, got, found, bob)
	}
	if _, found := bound(third); found {
		t.Fatalf("the replaced account's run %s still binds after another account signed in", third)
	}
	if got, _ := sessionGeneration(t, sessions, email); got != generation+1 {
		t.Fatalf("another account's verified sign-in left the session generation at %d, want %d", got, generation+1)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.Subject != "subject-2" {
		t.Fatalf("the membership after another account's verified sign-in: %#v %v, want subject-2 recorded", membership, err)
	}

	moved := auth.Principal{Issuer: "https://issuer.example/pool", Subject: bob.Subject}
	fifth, err := people.SignInPrincipal(ctx, email, "refresh-moved", "", "", moved)
	if err != nil {
		t.Fatal(err)
	}
	if got, found := bound(fifth); fifth == fourth || !found || got != moved {
		t.Fatalf("another issuer's sign-in naming the same subject: run %s (before %s) binds %+v found=%t, want a new run binding %+v", fifth, fourth, got, found, moved)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.Subject != "subject-2" {
		t.Fatalf("the membership after a group sign-in: %#v %v, want the Workspace subject kept", membership, err)
	}

	if _, err := people.SignInPrincipal(ctx, email, "refresh-none", "", "", auth.Principal{Issuer: moved.Issuer}); err == nil {
		t.Error("a verified sign-in whose principal names no subject was recorded, want a refusal")
	}
	if got, found := bound(fifth); !found || got != moved {
		t.Errorf("the refused sign-in changed the binding: %+v found=%t, want %+v", got, found, moved)
	}
	if got, found := bound("not-a-run"); found {
		t.Errorf("a run that is no uuid binds %+v", got)
	}
	if got, found, err := people.BoundPrincipal(ctx, "nobody-"+email, fifth); err != nil || found {
		t.Errorf("another address at this address's run: %+v found=%t %v, want nothing", got, found, err)
	}
}
