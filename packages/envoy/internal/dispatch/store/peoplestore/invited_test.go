package peoplestore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	invitedGuest      = "guest@outside.example"
	invitedRegistered = "registered@outside.example"
)

// seedInvitations is a database whose project SHARED lists invitedGuest and whose admin registered
// invitedRegistered as a full member no sign-in stamped. Row security is on, since an invited sign-in
// of a new person writes a restricted member (store.RequireRowSecurity).
func seedInvitations(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	storetest.TurnRowSecurityOn(t, database)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('SHARED', 'Shared', 'owner@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by)
			values ('SHARED', 'person', '`+invitedGuest+`', '{"kind":"user","id":"owner@example.com"}');
		insert into people (email, member_kind, registered_at) values ('`+invitedRegistered+`', 'full', now());
	`); err != nil {
		t.Fatalf("seed the invitations: %v", err)
	}
	return database
}

func invitedMemberKind(t *testing.T, database *store.Store, email string) (string, bool) {
	t.Helper()
	var kind string
	var invited bool
	if err := database.Pool.QueryRow(context.Background(), `select member_kind, invited_sign_in from people where email = $1`, email).Scan(&kind, &invited); err != nil {
		t.Fatalf("read %s: %v", email, err)
	}
	return kind, invited
}

// An invited sign-in settles the person under their invitation in its own transaction: a new person
// a list names becomes a restricted member, a registered person keeps the kind registered, an email
// nothing invites is access.ErrNotInvited and makes no row, a full member no admin registered is
// access.ErrFullMemberStays and changes nothing, and none of these ends a session or
// logs a revocation, since no sign-in stamped the row before. A later Workspace sign-in of the
// address records that no invitation admitted it.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the WARN a revocation logs.
func TestPgPeopleStoreSignsInAnInvitedPersonUnderTheirInvitation(t *testing.T) {
	ctx := context.Background()
	database := seedInvitations(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	logs := captureLogs(t)

	for _, row := range []struct{ email, kind string }{{invitedGuest, "restricted"}, {invitedRegistered, "full"}} {
		if _, err := people.SignInInvited(ctx, row.email, "subject-of-"+row.email, "refresh-1", "", nil); err != nil {
			t.Fatalf("the invited sign-in of %s: %v", row.email, err)
		}
		if kind, invited := invitedMemberKind(t, database, row.email); kind != row.kind || !invited {
			t.Errorf("%s after the invited sign-in is a %q member, invited sign-in %t; want %q and true", row.email, kind, invited, row.kind)
		}
		membership, found, err := people.Membership(ctx, row.email)
		if err != nil || !found || !membership.InvitedSignIn || membership.Subject != "subject-of-"+row.email || membership.RefreshToken != "refresh-1" {
			t.Errorf("the membership of %s reads %#v (found %t, %v), want the invited sign-in's subject and refresh token", row.email, membership, found, err)
		}
		if _, found := sessionGeneration(t, sessions, row.email); found {
			t.Errorf("the first invited sign-in of %s touched user_sessions", row.email)
		}
	}
	if strings.Contains(logs.String(), "another Google account") {
		t.Errorf("a first invited sign-in logged a revocation:\n%s", logs.String())
	}

	const stranger = "stranger@outside.example"
	if _, err := people.SignInInvited(ctx, stranger, "subject-3", "refresh-1", "", nil); !errors.Is(err, access.ErrNotInvited) {
		t.Errorf("the invited sign-in of an email nothing invites: %v, want access.ErrNotInvited", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from people where email = $1`, stranger).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("a refused invited sign-in left %d rows (%v), want none", rows, err)
	}

	const full = "full@outside.example"
	for _, seed := range []string{
		`insert into people (email, member_kind) values ($1, 'full')`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
			values ('SHARED', 'person', $1, '{"kind":"user","id":"owner@example.com"}')`,
	} {
		if _, err := database.Pool.Exec(ctx, seed, full); err != nil {
			t.Fatalf("list a full member no admin registered: %v", err)
		}
	}
	if _, err := people.SignInInvited(ctx, full, "subject-4", "refresh-1", "", nil); !errors.Is(err, access.ErrFullMemberStays) {
		t.Errorf("the invited sign-in of a full member no admin registered: %v, want access.ErrFullMemberStays", err)
	}
	var kind string
	var untouched bool
	if err := database.Pool.QueryRow(ctx, `select member_kind, sub is null and refresh_token is null and not invited_sign_in and signin_epoch = 0
		from people where email = $1`, full).Scan(&kind, &untouched); err != nil || kind != "full" || !untouched {
		t.Errorf("the refused full member reads %q, untouched %t (%v), want full and no sign-in written", kind, untouched, err)
	}

	if err := people.SignInSubject(ctx, invitedRegistered, "subject-of-"+invitedRegistered, "refresh-2", ""); err != nil {
		t.Fatal(err)
	}
	if membership, _, err := people.Membership(ctx, invitedRegistered); err != nil || membership.InvitedSignIn {
		t.Errorf("a sign-in the rule admitted reads invited sign-in %t (%v), want false", membership.InvitedSignIn, err)
	}
}

// The hourly confirmation of an invited sign-in confirms it while an invitation stands, ends it with
// every session of the address once none does, and changes nothing where a newer sign-in replaced
// the one it judged.
func TestPgPeopleStoreConfirmInvitedJudgedEndsTheSignInOnceNoInvitationStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedInvitations(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	sessions := NewPgSessionStore(database.Pool)
	membership := func() auth.PersonMembership {
		t.Helper()
		membership, found, err := people.Membership(ctx, invitedGuest)
		if err != nil || !found {
			t.Fatalf("membership of %s: found=%t err=%v", invitedGuest, found, err)
		}
		return membership
	}
	if _, err := people.SignInInvited(ctx, invitedGuest, "subject-1", "refresh-1", "", nil); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(ctx, invitedGuest)
	if err != nil {
		t.Fatal(err)
	}

	confirmed, ended, err := people.ConfirmInvitedJudged(ctx, invitedGuest, membership(), "refresh-2")
	if err != nil || !confirmed || ended || membership().RefreshToken != "refresh-2" {
		t.Fatalf("the confirmation of a person still invited: confirmed %t, ended %t, %v, token %q; want confirmed with refresh-2",
			confirmed, ended, err, membership().RefreshToken)
	}

	stale := membership()
	if _, err := people.SignInInvited(ctx, invitedGuest, "subject-1", "refresh-3", "", nil); err != nil {
		t.Fatal(err)
	}
	if confirmed, ended, err := people.ConfirmInvitedJudged(ctx, invitedGuest, stale, "refresh-4"); err != nil || confirmed || ended || membership().RefreshToken != "refresh-3" {
		t.Fatalf("the confirmation of a replaced sign-in: confirmed %t, ended %t, %v, token %q; want neither, refresh-3 kept",
			confirmed, ended, err, membership().RefreshToken)
	}

	if _, err := database.Pool.Exec(ctx, `delete from project_access where principal = $1`, invitedGuest); err != nil {
		t.Fatal(err)
	}
	confirmed, ended, err = people.ConfirmInvitedJudged(ctx, invitedGuest, membership(), "refresh-5")
	if err != nil || confirmed || !ended {
		t.Fatalf("the confirmation once no invitation stands: confirmed %t, ended %t, %v; want ended", confirmed, ended, err)
	}
	if got := membership(); got.RefreshToken != "" || got.Confirmed {
		t.Errorf("the ended sign-in reads %#v, want no refresh token and no confirmation", got)
	}
	if got, _ := sessionGeneration(t, sessions, invitedGuest); got != generation+1 {
		t.Errorf("the session generation is %d after the end, want %d: every cookie of the address ended", got, generation+1)
	}
}
