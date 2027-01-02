//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const passingWriter = `'{"kind":"user","id":"carol"}'`

// TestAnInsertPassesKeysOnWhereAnEarlierRowCanNameIt puts a function that fails in the place of each propagation. A node of the
// graph is written before its document, comment or message, and no row names an event before it is stored. The control changes
// each stored row, which calls the propagation.
func TestAnInsertPassesKeysOnWhereAnEarlierRowCanNameIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	insert := func(table string, place int) string {
		id := fmt.Sprintf("'7d000000-0000-4000-8000-%012d'", place)
		return map[string]string{
			"artifacts": fmt.Sprintf(`insert into artifacts (id, project_key, slug, name, kind, created_by) values (%s, 'SEEDA', 'passing-%d', 'Passing', 'doc', %s)`, id, place, passingWriter),
			"comments":  fmt.Sprintf(`insert into comments (id, issue_key, author, body) values (%s, 'KEYCASE-1', %s, 'a word')`, id, passingWriter),
			"events": fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
				values ('KEYCASE-1', %d, 'comment.created', %s, jsonb_build_object('id', %s), false)`, place, passingWriter, id),
			"messages": fmt.Sprintf(`insert into messages (id, issue_key, author, body) values (%s, 'KEYCASE-1', %s, 'a word')`, id, passingWriter),
		}[table]
	}
	for _, name := range insertPassTables {
		changeRow(t, database, insert(name, 1))
	}
	for _, name := range insertPassTables {
		changeRow(t, database, `create or replace function public.`+name+`_row_security_propagate() returns trigger language plpgsql as
			$$ begin raise exception 'the propagation was called'; end $$`)
	}
	called := func(statement string) bool {
		t.Helper()
		_, err := database.Pool.Exec(t.Context(), statement)
		if err != nil && !strings.Contains(err.Error(), "the propagation was called") {
			t.Fatalf("%s: %v", statement, err)
		}
		return err != nil
	}
	for _, name := range insertPassTables {
		if calls, want := called(insert(name, 2)), name != "events"; calls != want {
			t.Errorf("an insert into %s calls the propagation: %t, want %t", name, calls, want)
		}
		key := RowSecurityClasses[name].KeyColumn()
		if !called(`update ` + name + ` set ` + key + ` = ` + key) {
			t.Errorf("control: an update of %s does not call the propagation", name)
		}
	}
}

// TestTheInsertPassGoesDownToWhatStoodBefore compares the functions and their triggers with those of the schema before the
// migration. The control compares them before the down file runs.
func TestTheInsertPassGoesDownToWhatStoodBefore(t *testing.T) {
	t.Parallel()
	const version = 20270101125500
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
