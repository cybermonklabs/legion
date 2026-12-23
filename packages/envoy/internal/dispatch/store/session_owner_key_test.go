package store_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheSessionOwnerKeyDoesNotUseLaterPersonTies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := store.OpenLatestMigratedTestStore(t)
	const session = "ses_owner_key"
	const latePerson = "late@example.test"
	execSQL(t, ctx, db.Pool, "seed the limited member", `insert into people (email, member_kind) values ($1, 'restricted')`, latePerson)
	execSQL(t, ctx, db.Pool, "seed the projectless session", `insert into agent_sessions (id) values ($1)`, session)
	readKey := func(stage, wantProject, wantOwner string, wantParties []string) {
		t.Helper()
		var project, owner string
		var parties []string
		if err := db.Pool.QueryRow(ctx, `select coalesce(project_key, ''), coalesce(owner, ''), parties
			from public.dispatch_session_owner($1)`, session).Scan(&project, &owner, &parties); err != nil {
			t.Fatalf("%s: read the session owner key: %v", stage, err)
		}
		if project != wantProject || owner != wantOwner || !slices.Equal(parties, wantParties) || (parties == nil) != (wantParties == nil) {
			t.Errorf("%s: session owner key = (%q, %q, %q); want (%q, %q, %q)", stage, project, owner, parties, wantProject, wantOwner, wantParties)
		}
	}
	readKey("before the late tie", "", "session:ses_owner_key", []string{"session:ses_owner_key"})
	if err := access.TieSession(ctx, db.Pool, session, latePerson); err != nil {
		t.Fatal(err)
	}
	var tied string
	if err := db.Pool.QueryRow(ctx, `select login from session_owners where session_id = $1`, session).Scan(&tied); err != nil || tied != latePerson {
		t.Fatalf("stored session tie = %q, %v; want %q", tied, err, latePerson)
	}
	readKey("after the late tie", "", "session:ses_owner_key", []string{"session:ses_owner_key"})
	seedProject(t, ctx, db.Pool, "PLACED")
	execSQL(t, ctx, db.Pool, "place the session", `update agent_sessions set project_key = 'PLACED' where id = $1`, session)
	readKey("after placement", "PLACED", "", nil)
}
