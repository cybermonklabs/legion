package delivery

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedSessionGroup(t *testing.T, ctx context.Context, pool *store.Pool, name string, sessions ...string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `
		with created as (
			insert into delivery_session_groups (name, created_by, updated_by)
			values ($1, '{"kind":"user","id":"alice"}', '{"kind":"user","id":"alice"}') returning id
		), members as (
			insert into delivery_session_group_members (session_id, group_id)
			select named.session_id, created.id from created cross join unnest($2::text[]) named(session_id)
		)
		select id::text from created`, name, sessions).Scan(&id); err != nil {
		t.Fatalf("seed session group %q %v: %v", name, sessions, err)
	}
	return id
}

func TestSessionGroupListFollowsItsSessionsCurrentPlacement(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		for _, member := range []bool{true, false} {
			name := "nonmember"
			if member {
				name = "member"
			}
			if open {
				name += "/full"
			} else {
				name += "/limited"
			}
			t.Run(name, func(t *testing.T) {
				database := storetest.Open(t)
				// A limited member reads a session without a project only as its one known person.
				storetest.CompleteSessionHistory(t, database)
				ctx, pool := t.Context(), database.Pool
				const reader = "group-reader@example.com"
				for _, statement := range []string{
					`insert into people (email, member_kind) values ($1, 'full')`,
					`insert into projects (key, name, default_assignee, owner, visibility) values
						('GROUPPUB', 'Visible group work', $1, $1, 'public'), ('GROUPPRIV', 'Hidden group work', $1, $1, 'private')`,
				} {
					if _, err := pool.Exec(ctx, statement, reader); err != nil {
						t.Fatal(err)
					}
				}
				for _, use := range []store.SessionUse{
					{Session: "steady", Person: reader, Project: "GROUPPUB", Broker: true},
					{Session: "moving", Person: reader},
				} {
					if _, err := store.RecordSessionUse(ctx, pool, use); err != nil {
						t.Fatal(err)
					}
				}
				members := []string{"steady"}
				if member {
					members = []string{"moving", "steady"}
				}
				id := seedSessionGroup(t, ctx, pool, "Unchanged crew", members...)

				requests := storetest.Request(t, database).Pool
				as := func(sees ...string) context.Context {
					return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
						Person: reader, Sees: sees, Open: open,
					}), t.Name(), []store.OwnerRule{OwnerManagesSessionGroups})
				}
				outside, inside := as("GROUPPUB"), as("GROUPPUB", "GROUPPRIV")
				list := func(viewer context.Context) []SessionGroup {
					t.Helper()
					groups, err := ListSessionGroups(viewer, requests)
					if err != nil {
						t.Fatal(err)
					}
					return groups
				}
				before := list(outside)
				if len(before) != 1 || before[0].ID != id || !reflect.DeepEqual(before[0].Sessions, members) {
					t.Fatalf("before the placement the reader lists %+v, want the complete group %s", before, id)
				}

				settled, err := store.RecordSessionUse(ctx, pool, store.SessionUse{
					Session: "moving", Person: reader, Project: "GROUPPRIV", Broker: true,
				})
				if err != nil || !settled {
					t.Fatalf("place the session in the hidden project: settled=%t error=%v", settled, err)
				}
				var project string
				if err := pool.QueryRow(ctx, `select project_key from agent_sessions where id = 'moving'`).Scan(&project); err != nil || project != "GROUPPRIV" {
					t.Fatalf("canonical session placement=%q error=%v, want GROUPPRIV", project, err)
				}
				want := before
				if member {
					want = []SessionGroup{}
				}
				if got := list(outside); !reflect.DeepEqual(got, want) {
					t.Errorf("a reader outside the hidden project lists %+v, want %+v", got, want)
				}

				for _, viewer := range []context.Context{outside, inside} {
					viewer, _ := storetest.WithOwnRequestStatements(viewer)
					for _, table := range []string{"delivery_session_groups", "delivery_session_group_members"} {
						var rows int
						refusal := "permission denied for table " + table
						if err := requests.QueryRow(viewer, `select count(*) from `+table).Scan(&rows); err == nil || !strings.Contains(err.Error(), refusal) {
							t.Errorf("request SQL reads %d rows of %s (%v), want %q", rows, table, err, refusal)
						}
						if tag, err := requests.Exec(viewer, `delete from `+table); err == nil || !strings.Contains(err.Error(), refusal) {
							t.Errorf("request SQL deletes %d rows of %s (%v), want %q", tag.RowsAffected(), table, err, refusal)
						}
					}
				}
				if got := list(inside); !reflect.DeepEqual(got, before) {
					t.Errorf("a reader of every session's project lists %+v, want the unchanged group %+v", got, before)
				}
			})
		}
	}
}

func TestSessionGroupListDeniesUnsetViewerSettings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('alice', 'full')`,
		`insert into projects (key, name, default_assignee) values ('GROUPUNSET', 'Unset viewer group', 'alice')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RecordSessionUse(ctx, pool, store.SessionUse{
		Session: "unset-member", Person: "alice", Project: "GROUPUNSET", Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	seedSessionGroup(t, ctx, pool, "Unset crew", "unset-member")

	groups, err := ListSessionGroups(ctx, pool)
	if err != nil {
		t.Fatalf("ListSessionGroups with unset viewer settings: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("unset viewer settings admitted %+v, want none", groups)
	}

	requests := storetest.Request(t, database).Pool
	authorized := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{
		Person: "alice", Sees: []string{"GROUPUNSET"}, Open: true,
	}), t.Name(), []store.OwnerRule{OwnerManagesSessionGroups})
	shown, err := ListSessionGroups(authorized, requests)
	if err != nil || len(shown) != 1 || shown[0].Name != "Unset crew" {
		t.Fatalf("authorized viewer control = %+v (%v), want Unset crew", shown, err)
	}
}
