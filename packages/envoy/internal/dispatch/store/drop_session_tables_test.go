package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	keepSessionRestrictions = 20261229100003
	dropSessionTables       = 20261229100006
)

var oldSessionTables = []string{"route_roster_session_projects", "session_projects", "session_projects_filled", "session_reached_projects"}

func openOldSessionStore(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, keepSessionRestrictions))
	for _, statement := range []string{
		`insert into people (email) values ('ann@example.com'), ('bob@example.com')`,
		`insert into projects (key, name, default_assignee, owner) values ('OLDA', 'Old A', 'ann@example.com', 'ann@example.com'), ('OLDB', 'Old B', 'ann@example.com', 'ann@example.com')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('OLDA', 'person', 'bob@example.com', '{"kind":"user","id":"ann@example.com"}')`,
		`insert into agent_sessions (id, target_project_keys) values ('with-a-row', '{OLDA}')`,
		`insert into session_projects (session_id, project_key) values ('with-a-row', 'OLDB')`,
		`insert into session_reached_projects (session_id, project_key, first_at) values
			('with-a-row', 'OLDB', '2026-01-01'), ('without-a-row', 'OLDA', '2026-01-01'), ('with-a-row', 'LATER', now() + interval '1 day')`,
	} {
		changeRow(t, database, statement)
	}
	return database
}

func standingSessionTables(t *testing.T, database *Store) []string {
	t.Helper()
	var standing []string
	if err := database.Pool.QueryRow(t.Context(), mergedTablesStanding, oldSessionTables).Scan(&standing); err != nil {
		t.Fatal(err)
	}
	return standing
}

func TestTheSessionTablesGoOnceTheirRestrictionsStandInTheSessionsRow(t *testing.T) {
	t.Parallel()
	database := openOldSessionStore(t)
	if err := database.migrate(t.Context(), migrationsThrough(t, dropSessionTables)); err != nil {
		t.Fatal(err)
	}
	if standing := standingSessionTables(t, database); len(standing) != 0 {
		t.Fatalf("the old tables %q stand", standing)
	}
	for session, want := range map[string]string{"with-a-row": "{OLDA,OLDB}", "without-a-row": "{OLDA}"} {
		var projects string
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys::text from agent_sessions where id = $1`, session).Scan(&projects); err != nil || projects != want {
			t.Errorf("%s holds the projects %s (%v), want %s", session, projects, err, want)
		}
	}
	for _, statement := range []string{
		`insert into route_roster (id, answered, sessions, sent_at, expires_at) values (true, true, '[{"session_id":"with-a-row"}]', now(), now() + interval '1 hour')
			on conflict (id) do update set sessions = excluded.sessions`,
		`update projects set owner = 'bob@example.com' where key = 'OLDA'`,
		`delete from project_access where project_key = 'OLDA'`,
		`update projects set visibility = 'private' where key = 'OLDA'`,
		`delete from projects where key = 'OLDB'`,
	} {
		changeRow(t, database, statement)
	}
}

func TestAPairThatIsWrittenAfterTheCopyDoesNotKeepTheSessionTables(t *testing.T) {
	t.Parallel()
	database := openOldSessionStore(t)
	changeRow(t, database, `insert into agent_sessions (id, target_project_keys) values ('anns', '{OLDB}')`)
	changeRow(t, database, `insert into session_owners (session_id, login) values ('anns', 'ann@example.com')`)
	if err := database.migrate(t.Context(), migrationsThrough(t, keepSessionRestrictions)); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'bob@example.com' where key = 'OLDA'`)
	var written int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from session_reached_projects where session_id = 'anns' and project_key = 'OLDA'`).Scan(&written); err != nil || written != 1 {
		t.Fatalf("the change of owner wrote %d pairs (%v), want the one of the access that ann lost", written, err)
	}
	if err := database.migrate(t.Context(), migrationsThrough(t, dropSessionTables)); err != nil {
		t.Fatal(err)
	}
	if standing := standingSessionTables(t, database); len(standing) != 0 {
		t.Errorf("the old tables %q stand", standing)
	}
	var projects string
	if err := database.Pool.QueryRow(t.Context(), `select target_project_keys::text from agent_sessions where id = 'anns'`).Scan(&projects); err != nil || projects != "{OLDB}" {
		t.Errorf("the session holds the projects %s (%v), want {OLDB} as before", projects, err)
	}
}

func TestARestrictionOnlyTheOldSessionTablesHoldKeepsThemAll(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, change, message string }{
		{"a pair that its session's row lacks", `update agent_sessions set target_project_keys = '{OLDA}' where id = 'with-a-row'`, "agent_sessions lacks 1 projects"},
		{"a project that the roster lists", `insert into route_roster (id, answered, sessions, sent_at, expires_at)
			values (true, true, '[{"session_id":"with-a-row","projects":["OLDA"]}]', now(), now() + interval '1 hour')`, "route_roster_session_projects lists a project"},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			database := openOldSessionStore(t)
			if err := database.migrate(t.Context(), migrationsThrough(t, keepSessionRestrictions)); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, held.change)
			var refused *pgconn.PgError
			if err := database.migrate(t.Context(), migrationsThrough(t, dropSessionTables)); !errors.As(err, &refused) ||
				refused.Code != pgerrcode.ObjectNotInPrerequisiteState || !strings.HasPrefix(refused.Message, held.message) {
				t.Fatalf("the drop returned %v, want a refusal that starts with %q", err, held.message)
			}
			if standing := standingSessionTables(t, database); !slices.Equal(standing, oldSessionTables) {
				t.Errorf("after the refusal %q stand, want all four", standing)
			}
		})
	}
}
