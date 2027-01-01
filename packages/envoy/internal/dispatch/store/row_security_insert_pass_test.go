package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	passingBroadcast = "7d000000-0000-4000-8000-000000000001"
	passingItem      = "7d000000-0000-4000-8000-000000000002"
	passingWriter    = `'{"kind":"user","id":"carol"}'`
)

// TestAnInsertPassesKeysOnToABroadcastAlone puts a function that fails in the place of each propagation. The control
// changes each stored row, which calls it.
func TestAnInsertPassesKeysOnToABroadcastAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into broadcasts (id, author, body, delivery) values ($1, `+passingWriter+`, 'to all', 'btw')`, passingBroadcast)
	for _, name := range insertPassTables {
		changeRow(t, database, `create or replace function public.`+name+`_row_security_propagate() returns trigger language plpgsql as
			$$ begin raise exception 'the propagation was called'; end $$`)
	}
	called := func(statement string, args ...any) bool {
		t.Helper()
		_, err := database.Pool.Exec(t.Context(), statement, args...)
		if err != nil && !strings.Contains(err.Error(), "the propagation was called") {
			t.Fatalf("%s: %v", statement, err)
		}
		return err != nil
	}
	inserts := map[string]string{
		"artifacts": `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'SEEDA', 'passing', 'Passing', 'doc', ` + passingWriter + `)`,
		"comments":  `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', ` + passingWriter + `, 'a word')`,
		"events": `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('KEYCASE-1', 1, 'comment.created', ` + passingWriter + `, jsonb_build_object('id', $1::text), false)`,
		"messages": `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', ` + passingWriter + `, 'a word')`,
	}
	for _, name := range insertPassTables {
		if called(inserts[name], passingItem) {
			t.Errorf("an insert into %s calls the propagation", name)
		}
		key := RowSecurityClasses[name].KeyColumn()
		if !called(`update ` + name + ` set ` + key + ` = ` + key) {
			t.Errorf("control: an update of %s does not call the propagation", name)
		}
	}
	if !called(`insert into messages (author, body, target, broadcast_id, broadcast_position) values (`+passingWriter+`, 'to all', 'person:dave', $1, 0)`, passingBroadcast) {
		t.Error("the insert of a broadcast's message does not call the propagation, so the broadcast takes nobody's keys")
	}
}

// TestABroadcastToAnAgentOfAPrivateProjectIsClosedToOthers takes a writer without a project. The broadcast of a writer who
// has one follows that project whatever its receivers are, so it would prove nothing. The control takes the insert's
// trigger away, and the broadcast is then open to a reader who sees no message of it.
func TestABroadcastToAnAgentOfAPrivateProjectIsClosedToOthers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('OPEN', 'Open', 'carol', 'public'), ('HIDE', 'Hide', 'dave', 'private')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('hidden-agent', 'HIDE', true)`)
	type sight struct {
		targets         []string
		outside, member bool
	}
	send := func() sight {
		t.Helper()
		var seen sight
		var broadcast string
		if err := database.Pool.QueryRow(t.Context(), `insert into broadcasts (author, body, delivery) values (`+passingWriter+`, 'private words', 'btw')
			returning id::text`).Scan(&broadcast); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `insert into messages (author, body, target, broadcast_id, broadcast_position)
			values (`+passingWriter+`, 'private words', 'session:hidden-agent', $1, 0)`, broadcast)
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys, `+admitsLink(t, RowSecurityClasses, "broadcasts", "{OPEN}")+`, `+
			admitsLink(t, RowSecurityClasses, "broadcasts", "{HIDE,OPEN}")+` from broadcasts t where id = $1`, broadcast).
			Scan(&seen.targets, &seen.outside, &seen.member); err != nil {
			t.Fatal(err)
		}
		return seen
	}
	if seen := send(); !slices.Equal(seen.targets, []string{"HIDE"}) || seen.outside || !seen.member {
		t.Errorf("the broadcast is %+v, want the project HIDE, closed to a reader of OPEN and open to a member of HIDE", seen)
	}
	changeRow(t, database, WithoutInsertStepForTest("messages"))
	if seen := send(); len(seen.targets) != 0 || !seen.outside {
		t.Errorf("control: without the insert's trigger the broadcast is %+v, want no project and open to a reader of OPEN", seen)
	}
}

// TestTheInsertPassGoesDownToWhatStoodBefore compares the functions and their triggers with those of the schema before the
// migration. The control compares them before the down file runs.
func TestTheInsertPassGoesDownToWhatStoodBefore(t *testing.T) {
	t.Parallel()
	const version = 20270101054500
	held := func(database *Store) []string {
		return readNames(t, database.Pool, `select pg_get_functiondef(p.oid) || pg_get_triggerdef(g.oid)
			from pg_trigger g join pg_proc p on p.oid = g.tgfoid
			where g.tgname like 'zz\_row\_security\_propagate%' and g.tgrelid = any(array['artifacts', 'comments', 'events', 'messages']::regclass[]) order by 1`)
	}
	stood, database := held(openMigratedTestStore(t, migrationBefore(t, version))), openMigratedTestStore(t, version)
	if len(stood) != len(insertPassTables) {
		t.Fatalf("%d propagations stood before the migration, want one of each of %v", len(stood), insertPassTables)
	}
	if slices.Equal(held(database), stood) {
		t.Error("control: the migration changes nothing")
	}
	down, err := RowSecurityInsertPassDownSQL()
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), down)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held(database), stood) {
		t.Error("the down file leaves other functions or triggers than stood before the migration")
	}
}
