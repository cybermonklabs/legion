package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestDeliverySessionGroupMembersFollowCanonicalSessionProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full'), ('delivery-other', 'full');
		insert into projects (key, name, default_assignee) values
			('SURFACE', 'Visible', 'delivery-party'), ('SECRET', 'Hidden', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by) values
			('00000000-0000-4000-8000-000000000951', 'Session protection', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}'),
			('00000000-0000-4000-8000-000000000952', 'Replacement group', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	for _, session := range []string{"delivery-unplaced", "delivery-visible", "delivery-hidden"} {
		use := SessionUse{Session: session, Person: "delivery-party"}
		if session != "delivery-unplaced" {
			use.Project, use.Broker = "SURFACE", true
			if session == "delivery-hidden" {
				use.Project = "SECRET"
			}
		}
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
		graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
			values ($1, '00000000-0000-4000-8000-000000000951')`, session)
	}
	for _, viewer := range []struct {
		name, person string
		open         bool
		want         []string
	}{
		{"full", "delivery-other", true, []string{"delivery-unplaced", "delivery-visible"}},
		{"source-party", "delivery-party", false, []string{"delivery-unplaced", "delivery-visible"}},
		{"nonparty", "delivery-other", false, []string{"delivery-visible"}},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: viewer.person, open: viewer.open})
			rows, err := tx.Query(t.Context(), `select session_id from delivery_session_group_members order by session_id`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || !slices.Equal(got, viewer.want) {
				t.Fatalf("members = %v, want %v: %v", got, viewer.want, err)
			}
			tag, err := tx.Exec(t.Context(), `update delivery_session_group_members
				set group_id = '00000000-0000-4000-8000-000000000952'`)
			if err != nil || tag.RowsAffected() != int64(len(viewer.want)) {
				t.Fatalf("member update affected %d rows, want %d: %v", tag.RowsAffected(), len(viewer.want), err)
			}
			tag, err = tx.Exec(t.Context(), `delete from delivery_session_group_members`)
			if err != nil || tag.RowsAffected() != int64(len(viewer.want)) {
				t.Fatalf("member delete affected %d rows, want %d: %v", tag.RowsAffected(), len(viewer.want), err)
			}
		})
	}
	for _, test := range []struct {
		name, person, session string
		open, allowed         bool
	}{
		{"full-projectless", "delivery-other", "delivery-unplaced", true, true},
		{"party-projectless", "delivery-party", "delivery-unplaced", false, true},
		{"nonparty-projectless", "delivery-other", "delivery-unplaced", false, false},
		{"visible-project", "delivery-other", "delivery-visible", false, true},
		{"hidden-project-full", "delivery-other", "delivery-hidden", true, false},
		{"hidden-project-party", "delivery-party", "delivery-hidden", false, false},
	} {
		t.Run("insert/"+test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `delete from delivery_session_group_members where session_id = $1`, test.session)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: test.person, open: test.open})
			_, err := tx.Exec(t.Context(), `insert into delivery_session_group_members (session_id, group_id)
				values ($1, '00000000-0000-4000-8000-000000000951')`, test.session)
			if test.allowed {
				if err != nil {
					t.Fatal(err)
				}
			} else if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("member insert answered %v, want SQLSTATE 42501", err)
			}
		})
	}
}

func TestDeliverySessionPlacementPreservesContentAndGraphPropagation(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full'), ('delivery-other', 'full');
		insert into projects (key, name, default_assignee) values ('SURFACE', 'Visible', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000953', 'Placement', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	const session = "delivery-placement"
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "delivery-party"}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, database.Pool, `
		insert into delivery_session_group_members (session_id, group_id) values ('delivery-placement', '00000000-0000-4000-8000-000000000953');
		insert into session_owners (session_id, login) values ('delivery-placement', 'delivery-party');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('session', 'delivery-placement', 'session', 'project', 'live', now(), '{"kind":"user","id":"delivery-party"}', 0);
	`)
	check := func(project, owner string, parties []string) {
		t.Helper()
		for _, source := range []struct{ relation, key, where string }{
			{"delivery_session_group_members", "project_key", "session_id = 'delivery-placement'"},
			{"session_owners", "project_key", "session_id = 'delivery-placement'"},
			{"graph_nodes", "subject_project", "kind = 'session' and id = 'delivery-placement'"},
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
	check("", "session:delivery-placement", []string{"person:delivery-party"})
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "delivery-other"}); err != nil {
		t.Fatal(err)
	}
	check("", "session:delivery-placement", []string{})
	if settled, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Project: "SURFACE", Broker: true}); err != nil || !settled {
		t.Fatalf("session placement settled=%t: %v", settled, err)
	}
	check("SURFACE", "", nil)
	tx := relationshipProbeTransaction(t, database)
	if err := CopyKeys(t.Context(), tx, "agent_sessions", map[string]any{"id": session}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("SURFACE", "", nil)
}
func TestDeliverySessionGroupMemberSourceReplacementCannotBypassProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('delivery-party', 'full');
		insert into projects (key, name, default_assignee) values
			('SURFACE', 'Visible', 'delivery-party'), ('SECRET', 'Hidden', 'delivery-party');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000954', 'Source replacement', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}');
	`)
	for _, use := range []SessionUse{
		{Session: "delivery-source", Project: "SURFACE", Broker: true},
		{Session: "delivery-replacement-visible", Project: "SURFACE", Broker: true},
		{Session: "delivery-replacement-hidden", Project: "SECRET", Broker: true},
		{Session: "delivery-replacement-owned", Person: "delivery-party"},
	} {
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
		values ('delivery-source', '00000000-0000-4000-8000-000000000954')`)
	for _, test := range []struct {
		name, person, session, project, owner string
		allowed                               bool
	}{
		{"visible", "delivery-other", "delivery-replacement-visible", "SURFACE", "", true},
		{"hidden", "delivery-party", "delivery-replacement-hidden", "", "", false},
		{"source-party", "delivery-party", "delivery-replacement-owned", "", "session:delivery-replacement-owned", true},
		{"source-nonparty", "delivery-other", "delivery-replacement-owned", "", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			relationshipSetViewer(t, tx, relationshipPolicyCase{person: test.person})
			var project, owner string
			err := tx.QueryRow(t.Context(), `update delivery_session_group_members set session_id = $1
				where session_id = 'delivery-source' returning coalesce(project_key, ''), coalesce(owner, '')`, test.session).Scan(&project, &owner)
			if !test.allowed {
				if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("source replacement answered %v, want SQLSTATE 42501", err)
				}
				return
			}
			if err != nil || project != test.project || owner != test.owner {
				t.Fatalf("replacement protection = (%q, %q), want (%q, %q): %v", project, owner, test.project, test.owner, err)
			}
		})
	}
}
