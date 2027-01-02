//go:build testhooks

package store

import (
	"slices"
	"testing"
)

func TestASessionsPlacementReachesItsOwnersAndItsNode(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('placed-person', 'full'), ('other-person', 'full');
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Visible', 'placed-person');
	`)
	const session = "placed-session"
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "placed-person"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, database.Pool, `
		insert into session_owners (session_id, login) values ('placed-session', 'placed-person');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('session', 'placed-session', 'session', 'project', 'live', now(), '{"kind":"user","id":"placed-person"}', 0);
	`)
	check := func(project, owner string, parties []string) {
		t.Helper()
		for _, source := range []struct{ relation, key, where string }{
			{"session_owners", "project_key", "session_id = 'placed-session'"},
			{"graph_nodes", "subject_project", "kind = 'session' and id = 'placed-session'"},
		} {
			partyColumn := "parties"
			if source.relation == "graph_nodes" {
				partyColumn = "subject_parties"
			}
			var gotProject, gotOwner string
			var gotParties []string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+source.key+`, ''), coalesce(owner, ''), `+partyColumn+
				` from `+source.relation+` where `+source.where).Scan(&gotProject, &gotOwner, &gotParties); err != nil {
				t.Fatal(err)
			}
			if gotProject != project || gotOwner != owner || !slices.Equal(gotParties, parties) {
				t.Errorf("%s protection = (%q, %q, %v), want (%q, %q, %v)", source.relation, gotProject, gotOwner, gotParties, project, owner, parties)
			}
		}
	}
	check("", "session:placed-session", []string{"person:placed-person"})
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "other-person"}); err != nil {
		t.Fatal(err)
	}
	check("", "session:placed-session", []string{})
	if settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Project: "SURFACE", Broker: true}); err != nil || !settled {
		t.Fatalf("session placement settled=%t: %v", settled, err)
	}
	check("SURFACE", "", nil)
	tx := relationshipProbeTransaction(t, database)
	if err := RowSecurityClasses.copyKeys(t.Context(), tx, "agent_sessions", map[string]string{"id": session}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("SURFACE", "", nil)
}
