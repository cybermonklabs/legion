package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const lostProjectFixture = `
	insert into people (email, member_kind) values ('ann', 'full'), ('bob', 'full'), ('rae', 'restricted');
	insert into projects (key, name, default_assignee, owner, visibility) values
		('LOST', 'Lost', 'olive', 'olive', 'private'), ('OTHER', 'Other', 'olive', 'olive', 'private');
	insert into agent_sessions (id, project_key, placed_by_broker, person) values
		('ann-in-lost', 'LOST', true, 'ann'), ('ann-in-other', 'OTHER', true, 'ann'), ('ann-unplaced', null, null, 'ann');
	insert into session_owners (session_id, login) values
		('ann-in-lost', 'ann'), ('ann-in-lost', 'ann'), ('ann-in-other', 'ann'), ('ann-unplaced', 'ann'),
		('bob-session', 'bob'), ('rae-session', 'rae'), ('zed-session', 'zed');
	insert into access_groups (name, owner) values ('team', 'olive'), ('ann', 'olive');
	insert into access_group_members (group_name, person) values ('team', 'ann'), ('team', 'rae'), ('ann', 'ann');`

const (
	lostProjectPublic       = `update projects set visibility = 'public' where key = 'LOST';`
	lostProjectPairRecorded = `insert into session_reached_projects (session_id, project_key) values ('ann-unplaced', 'LOST');`
)

var annLostTheProject = []string{"ann-in-lost LOST", "ann-in-other LOST", "ann-unplaced LOST"}

type lostProjectRow struct {
	name, arrange, change string
	want                  []string
}

func listOnLostProject(kind, principal string) string {
	return fmt.Sprintf(`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('LOST', '%s', '%s', '{"kind":"user","id":"olive"}');`, kind, principal)
}

func unlistFromLostProject(kind, principal string) string {
	return fmt.Sprintf(`delete from project_access
		where project_key = 'LOST' and principal_kind = '%s' and principal = '%s';`, kind, principal)
}

func giveLostProjectTo(owner string) string {
	return fmt.Sprintf(`update projects set owner = '%s' where key = 'LOST';`, owner)
}

func checkLostProjectRows(t *testing.T, rows []lostProjectRow) {
	t.Helper()
	database := openTestStore(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			for _, statement := range []string{lostProjectFixture + row.arrange, row.change} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			stored, err := tx.Query(t.Context(), `select session_id || ' ' || project_key from session_reached_projects order by 1`)
			if err != nil {
				t.Fatal(err)
			}
			pairs, err := pgx.CollectRows(stored, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(pairs, row.want) {
				t.Errorf("session_reached_projects holds %q, want %q", pairs, row.want)
			}
		})
	}
}

func TestARemovedGrantRecordsTheProjectItsPersonLost(t *testing.T) {
	t.Parallel()
	checkLostProjectRows(t, []lostProjectRow{
		{
			name:    "the only grant, wherever the person's sessions are placed",
			arrange: listOnLostProject("person", "ann"),
			change:  unlistFromLostProject("person", "ann"),
			want:    annLostTheProject,
		},
		{
			name:    "a person who owns the project",
			arrange: giveLostProjectTo("ann") + listOnLostProject("person", "ann"),
			change:  unlistFromLostProject("person", "ann"),
		},
		{
			name:    "a full member of a listed group",
			arrange: listOnLostProject("group", "team") + listOnLostProject("person", "ann"),
			change:  unlistFromLostProject("person", "ann"),
		},
		{
			name:    "a restricted member of a listed group",
			arrange: listOnLostProject("group", "team") + listOnLostProject("person", "rae"),
			change:  unlistFromLostProject("person", "rae"),
			want:    []string{"rae-session LOST"},
		},
		{
			name:    "a full member of a public project",
			arrange: lostProjectPublic + listOnLostProject("person", "ann"),
			change:  unlistFromLostProject("person", "ann"),
		},
		{
			name:    "a person with no people row on a public project",
			arrange: lostProjectPublic + listOnLostProject("person", "zed"),
			change:  unlistFromLostProject("person", "zed"),
		},
		{
			name:    "a restricted member of a public project",
			arrange: lostProjectPublic + listOnLostProject("person", "rae"),
			change:  unlistFromLostProject("person", "rae"),
			want:    []string{"rae-session LOST"},
		},
		{
			name:    "a pair recorded before",
			arrange: lostProjectPairRecorded + listOnLostProject("person", "ann"),
			change:  unlistFromLostProject("person", "ann"),
			want:    annLostTheProject,
		},
		{
			name: "a grant that does not exist, with the event its removal still appends",
			change: unlistFromLostProject("person", "ann") + `
				insert into events (project_key, type, actor, payload, notify, seq) values ('LOST', 'project.access_changed',
					'{"kind":"user","id":"olive"}', '{"project":"LOST","change":"person_removed","visibility":"private"}', false, 1);
				insert into project_access_changes (event_id, principal, owner, visibility)
				select id, 'ann', 'olive', 'private' from events where type = 'project.access_changed'`,
		},
		{
			name:    "a deleted project",
			arrange: listOnLostProject("person", "ann"),
			change:  `delete from projects where key = 'LOST'`,
		},
		{
			name:    "a group's grant, where the group has a person's name",
			arrange: listOnLostProject("group", "ann"),
			change:  unlistFromLostProject("group", "ann"),
		},
	})
}

func TestAnOwnerChangeRecordsTheProjectItsPreviousOwnerLost(t *testing.T) {
	t.Parallel()
	checkLostProjectRows(t, []lostProjectRow{
		{
			name:    "the previous owner, and not the new one",
			arrange: giveLostProjectTo("ann"),
			change:  giveLostProjectTo("bob"),
			want:    annLostTheProject,
		},
		{
			name:    "a previous owner with a grant",
			arrange: giveLostProjectTo("ann") + listOnLostProject("person", "ann"),
			change:  giveLostProjectTo("bob"),
		},
		{
			name:    "a previous owner who is a full member of a listed group",
			arrange: giveLostProjectTo("ann") + listOnLostProject("group", "team"),
			change:  giveLostProjectTo("bob"),
		},
		{
			name:    "a previous owner who is a restricted member of a listed group",
			arrange: giveLostProjectTo("rae") + listOnLostProject("group", "team"),
			change:  giveLostProjectTo("bob"),
			want:    []string{"rae-session LOST"},
		},
		{
			name:    "a previous owner who is a full member, of a public project",
			arrange: lostProjectPublic + giveLostProjectTo("ann"),
			change:  giveLostProjectTo("bob"),
		},
		{
			name:    "a previous owner with no people row, of a public project",
			arrange: lostProjectPublic + giveLostProjectTo("zed"),
			change:  giveLostProjectTo("bob"),
		},
		{
			name:    "a previous owner who is a restricted member, of a public project",
			arrange: lostProjectPublic + giveLostProjectTo("rae"),
			change:  giveLostProjectTo("bob"),
			want:    []string{"rae-session LOST"},
		},
		{
			name:    "a pair recorded before",
			arrange: giveLostProjectTo("ann") + lostProjectPairRecorded,
			change:  giveLostProjectTo("bob"),
			want:    annLostTheProject,
		},
	})
}

func TestTheOwnerChangeTriggerRunsOnlyWhereTheOwnerChanges(t *testing.T) {
	t.Parallel()
	arrange := giveLostProjectTo("ann") + `
		create or replace function public.record_project_owner_changed() returns trigger language plpgsql as $$
		begin
			insert into public.session_reached_projects (session_id, project_key) values ('every-run', new.key);
			return null;
		end $$;`
	checkLostProjectRows(t, []lostProjectRow{
		{
			name:    "an event's update of last_seq",
			arrange: arrange,
			change:  `update projects set last_seq = last_seq + 1 where key = 'LOST'`,
		},
		{
			name:    "the owner the project has already",
			arrange: arrange,
			change:  giveLostProjectTo("ann"),
		},
		{
			name:    "another owner",
			arrange: arrange,
			change:  giveLostProjectTo("bob"),
			want:    []string{"every-run LOST"},
		},
	})
}
