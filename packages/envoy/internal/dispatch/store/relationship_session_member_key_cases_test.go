package store

import (
	"slices"
	"testing"
)

func relationshipSessionMemberKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:     "delivery-session-member-parent",
		Tables:   []string{"delivery_session_group_members"},
		Seed:     relationshipSessionMemberSeed,
		Move:     relationshipSessionMemberMove,
		WriteOld: relationshipSessionMemberOldWrite,
		Verify:   relationshipVerifySessionMember,
	}
}
func relationshipSessionMemberSeed(t *testing.T, database *Store) {
	t.Helper()
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-key-party', 'full');
		insert into projects (key, name, default_assignee) values ('MEMBER', 'Member placement', 'delivery-key-party');
		insert into delivery_session_groups (id, name, created_by, updated_by) values
			('00000000-0000-4000-8000-000000000961', 'Key member original', '{"kind":"user","id":"delivery-key-party"}', '{"kind":"user","id":"delivery-key-party"}'),
			('00000000-0000-4000-8000-000000000962', 'Key member replacement', '{"kind":"user","id":"delivery-key-party"}', '{"kind":"user","id":"delivery-key-party"}');
	`)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "delivery-key-member", Person: "delivery-key-party"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
		values ('delivery-key-member', '00000000-0000-4000-8000-000000000961')`)
}

func relationshipSessionMemberMove(t *testing.T, database *Store) {
	t.Helper()
	if settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "delivery-key-member", Project: "MEMBER", Broker: true}); err != nil || !settled {
		t.Fatalf("place the member's actual session: settled=%t error=%v", settled, err)
	}
}

func relationshipSessionMemberOldWrite(t *testing.T, database *Store) {
	t.Helper()
	graphRelationshipExec(t, database.Pool, `update delivery_session_group_members
		set group_id = '00000000-0000-4000-8000-000000000962' where session_id = 'delivery-key-member'`)
}

func relationshipVerifySessionMember(t *testing.T, database *Store, phase string) {
	t.Helper()
	var project, owner, group string
	var parties []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(owner, ''), parties, group_id::text
		from delivery_session_group_members where session_id = 'delivery-key-member'`).Scan(&project, &owner, &parties, &group); err != nil {
		t.Fatal(err)
	}
	wantProject, wantOwner := "", "session:delivery-key-member"
	wantParties := []string{"person:delivery-key-party"}
	wantGroup := "00000000-0000-4000-8000-000000000961"
	if phase == "moved" {
		wantProject, wantOwner, wantParties = "MEMBER", "", nil
	}
	if phase == "old-write" {
		wantGroup = "00000000-0000-4000-8000-000000000962"
	}
	if project != wantProject || owner != wantOwner || !slices.Equal(parties, wantParties) || group != wantGroup {
		t.Errorf("%s: member protection/group = (%q, %q, %v, %q), want (%q, %q, %v, %q)",
			phase, project, owner, parties, group, wantProject, wantOwner, wantParties, wantGroup)
	}
}
