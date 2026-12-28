package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestDeliverySessionGroupTablesRefuseEveryRequestViewer(t *testing.T) {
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
	sessions := []string{"delivery-unplaced", "delivery-visible", "delivery-hidden"}
	for _, session := range sessions {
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
	for _, viewer := range []relationshipPolicyCase{
		{name: "full", person: "delivery-other", open: true},
		{name: "full-source-party", person: "delivery-party", open: true},
		{name: "source-party", person: "delivery-party"},
		{name: "nonparty", person: "delivery-other"},
		{name: "unset", unset: true},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			relationshipGrantRequestRights(t, tx, "delivery_session_groups", "delivery_session_group_members")
			relationshipSetViewer(t, tx, viewer)
			for _, table := range []string{"delivery_session_groups", "delivery_session_group_members"} {
				var count int
				if err := tx.QueryRow(t.Context(), `select count(*) from `+table).Scan(&count); err != nil || count != 0 {
					t.Errorf("request read %d rows of %s, want none: %v", count, table, err)
				}
			}
			for _, statement := range []string{
				`update delivery_session_groups set name = 'Renamed by a request'`,
				`update delivery_session_group_members set group_id = '00000000-0000-4000-8000-000000000952'`,
				`update delivery_session_group_members set session_id = 'delivery-replacement'`,
				`delete from delivery_session_group_members`,
				`delete from delivery_session_groups`,
			} {
				tag, err := tx.Exec(t.Context(), statement)
				if err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
				if tag.RowsAffected() != 0 {
					t.Errorf("%s affected %d rows, want none", statement, tag.RowsAffected())
				}
			}
		})
		inserts := map[string]string{
			"group": `insert into delivery_session_groups (name, created_by, updated_by)
				values ('Request group', '{"kind":"user","id":"delivery-party"}', '{"kind":"user","id":"delivery-party"}')`,
		}
		for _, session := range sessions {
			inserts[session] = `insert into delivery_session_group_members (session_id, group_id)
				values ('` + session + `', '00000000-0000-4000-8000-000000000951')`
		}
		for name, statement := range inserts {
			t.Run(viewer.name+"/insert/"+name, func(t *testing.T) {
				tx := relationshipProbeTransaction(t, database)
				graphRelationshipExec(t, tx, `delete from delivery_session_group_members`)
				relationshipGrantRequestRights(t, tx, "delivery_session_groups", "delivery_session_group_members")
				relationshipSetViewer(t, tx, viewer)
				if _, err := tx.Exec(t.Context(), statement); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("request insert answered %v, want SQLSTATE 42501", err)
				}
			})
		}
	}
}

func TestDeliverySessionPlacementPreservesContentAndGraphPropagation(t *testing.T) {
	t.Parallel()
	for _, complete := range []bool{false, true} {
		t.Run(fmt.Sprintf("history-complete=%t", complete), func(t *testing.T) {
			database := openTestStore(t)
			graphRelationshipExec(t, database.Pool, `
				insert into people (email, member_kind) values ('delivery-party', 'full'), ('delivery-other', 'full');
				insert into projects (key, name, default_assignee) values ('SURFACE', 'Visible', 'delivery-party');
			`)
			setSessionHistory(t, database, "")
			if complete {
				setSessionHistory(t, database, "-infinity")
			}
			const session = "delivery-placement"
			if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "delivery-party"}); err != nil {
				t.Fatal(err)
			}
			graphRelationshipExec(t, database.Pool, `
				insert into session_owners (session_id, login) values ('delivery-placement', 'delivery-party');
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('session', 'delivery-placement', 'session', 'project', 'live', now(), '{"kind":"user","id":"delivery-party"}', 0);
			`)
			check := func(project, owner string, parties []string) {
				t.Helper()
				for _, source := range []struct{ relation, key, where string }{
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
			parties := []string{}
			if complete {
				parties = []string{"person:delivery-party"}
			}
			check("", "session:delivery-placement", parties)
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
		})
	}
}

func TestSessionGroupEditsAndSessionPlacementsDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	graphRelationshipExec(t, database.Pool, `
		insert into people (email, member_kind) values ('group-race', 'full');
		insert into projects (key, name, default_assignee) values ('RACE', 'Placement race', 'group-race');
		insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-000000000955', 'Racing membership', '{"kind":"user","id":"group-race"}', '{"kind":"user","id":"group-race"}');
	`)
	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted} {
		for _, placementFirst := range []bool{false, true} {
			name := string(isolation) + "/edit-first"
			if placementFirst {
				name = string(isolation) + "/placement-first"
			}
			t.Run(name, func(t *testing.T) {
				session := "racing-member/" + name
				if _, err := RecordSessionUse(ctx, database.Pool, SessionUse{Session: session, Person: "group-race"}); err != nil {
					t.Fatal(err)
				}
				graphRelationshipExec(t, database.Pool, `insert into delivery_session_group_members (session_id, group_id)
					values ($1, '00000000-0000-4000-8000-000000000955')`, session)

				placement, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
				if err != nil {
					t.Fatal(err)
				}
				defer placement.Rollback(ctx)
				var parent string
				if err := placement.QueryRow(ctx, `select id from agent_sessions where id = $1`, session).Scan(&parent); err != nil {
					t.Fatal(err)
				}
				edit := relationshipProbeTransaction(t, database)
				for _, tx := range []pgx.Tx{placement, edit} {
					graphRelationshipExec(t, tx, `set local lock_timeout = '2s'`)
				}
				place := func() {
					t.Helper()
					settled, err := RecordSessionUse(ctx, placement, SessionUse{Session: session, Project: "RACE", Broker: true})
					if err != nil || !settled {
						t.Fatalf("place the session beside its group's edit: settled=%t error=%v", settled, err)
					}
				}
				if placementFirst {
					place()
				}
				if _, err := edit.Exec(ctx, `delete from delivery_session_group_members where session_id = $1`, session); err != nil {
					t.Fatalf("remove the member beside its session's placement: %v", err)
				}
				if !placementFirst {
					place()
				}
				if _, err := edit.Exec(ctx, `insert into delivery_session_group_members (session_id, group_id)
					values ($1, '00000000-0000-4000-8000-000000000955')`, session); err != nil {
					t.Fatalf("add the member again beside its session's placement: %v", err)
				}
				if err := edit.Commit(ctx); err != nil {
					t.Fatalf("commit the group's edit: %v", err)
				}
				if err := placement.Commit(ctx); err != nil {
					t.Fatalf("commit the session's placement: %v", err)
				}
				var project, group string
				if err := database.Pool.QueryRow(ctx, `select s.project_key, m.group_id::text from agent_sessions s
					join delivery_session_group_members m on m.session_id = s.id where s.id = $1`, session).Scan(&project, &group); err != nil {
					t.Fatal(err)
				}
				if project != "RACE" || group != "00000000-0000-4000-8000-000000000955" {
					t.Fatalf("after both commits the session is in project %q and group %q, want RACE and the edited group", project, group)
				}
			})
		}
	}
}
