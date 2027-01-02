//go:build testhooks

package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func unplacedRows(request, run string) []string {
	return []string{
		`insert into going_requests (id, author, project, words, ends_at)
			values ('` + request + `', '{"kind":"user","id":"carol"}', 'HOME', 'who holds it?', now() + interval '1 hour')`,
		`insert into going_request_sources (request_id, kind, item_id) values ('` + request + `', 'issue', 'HOME-1')`,
		`insert into going_request_posts (request_id, comment_id) values ('` + request + `', '9d000000-0000-4000-8000-0000000000cc')`,
		`insert into going_events (request_id, sequence, name, data) values ('` + request + `', 1, 'text', '{"text":"the holder"}')`,
		`insert into going_runs (id, author_login, words, context, conversation_id, level, mode, state)
			values ('` + run + `', 'carol', 'what is late?', '{"project":"HOME"}', '` + run + `', 'standard', 'ask', 'done')`,
		`insert into going_run_steps (run_id, step, kind, body, note) values ('` + run + `', 1, 'tool', '{}', '')`,
		`insert into going_plans (run_id, plan, step, state, summary, version, proposal) values ('` + run + `', 1, 1, 'waiting', '', '', '{}')`,
		`insert into going_run_events (run_id, sequence, name, data) values ('` + run + `', 1, 'plan', '{"plan":1}')`,
		`insert into going_plan_rows (run_id, plan, row, change, needs, state, shown) values ('` + run + `', 1, 0, '{}', '{}', 'waiting', '{}')`,
		`insert into going_plan_landings (run_id, plan, row, step, call, answer) values ('` + run + `', 1, 0, 1, 1, '{}')`,
	}
}

// TestNobodyReadsARowOfTheCommandBarThatNobodyCanPlace stores such rows before their tables have keys, which the key fill
// gives them, and after. Every row then has its keys. While no project is private a full member reads them all, and beside a
// private project nobody reads one, not even the person who asked. A run itself has its sources, so it isn't closed.
// The fill passes by a table that leaves. Its rows live an hour, so those from before are deleted here.
func TestNobodyReadsARowOfTheCommandBarThatNobodyCanPlace(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"HOME", "OTHER"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME", "number": 1,
		"claimed_by": map[string]any{"kind": "session", "id": "holder"}, "claimed_at": "2001-01-01T00:00:00Z"})
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, unplacedRows("9d000000-0000-4000-8000-000000000001", "9d000000-0000-4000-8000-000000000002")...)
	}); err != nil {
		t.Fatal(err)
	}
	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return !slices.Contains(goingTables, fill.table) })
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatal(err)
	}
	for _, table := range goingTables {
		if RowSecurityClasses[table].Leaving != "" {
			changeRow(t, database, `delete from `+table)
		}
	}
	later := []string{`alter table going_requests disable trigger item_guard_insert`, `alter table going_runs disable trigger item_guard_insert`}
	for _, statement := range append(later, unplacedRows("9d000000-0000-4000-8000-000000000003", "9d000000-0000-4000-8000-000000000004")...) {
		changeRow(t, database, statement)
	}
	requireRowSecurityExpectedKeys(t, database, goingTables)

	closed := map[string]int{}
	for _, table := range goingTables {
		if without := countRowSecurityRows(t, database, table, RowSecurityClasses.unfilledRow(table, "t")); without != 0 {
			t.Errorf("%d rows of %s have no keys, want none", without, table)
		}
		switch {
		case RowSecurityClasses[table].Leaving != "":
			closed[table] = 1
		case table != "going_runs":
			closed[table] = 2
		}
	}
	turnRowSecurityOnForTest(t, database)
	request, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	read := func(person string) map[string]int {
		t.Helper()
		held := map[string]int{}
		for table := range closed {
			var rows int
			if err := request.QueryRow(WithViewer(t.Context(), Viewer{Person: person, Sees: []string{"HOME", "OTHER"}, Open: true}), `select count(*) from `+table).Scan(&rows); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			if rows != 0 {
				held[table] = rows
			}
		}
		return held
	}
	if held := read("dave"); !maps.Equal(held, closed) {
		t.Errorf("a full member reads %v while no project is private, want %v", held, closed)
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`)
	for _, person := range []string{"carol", "dave"} {
		if held := read(person); len(held) != 0 {
			t.Errorf("%s, who sees every project, reads the closed rows %v beside a private project, want none", person, held)
		}
	}
}

func TestTheKeyFillWaitsWhereAStepOfTheCommandBarBeginsAgain(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, 20270101160000)
	for started, again := range map[string][]string{"comments": nil, "going_run_steps": {"going_run_steps"}} {
		t.Run(started, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			setKeyFillSteps(t, database, nil, 0, []string{started})
			changeRow(t, database, unpauseKeyFill)
			migrateAbove(t, database, before, 20270101160000)
			if begun := readNames(t, database.Pool, `select table_name from key_fills where done_at is null and started_at is not null`); !slices.Equal(begun, again) {
				t.Errorf("the steps %v begin again, want %v", begun, again)
			}
			requireKeyFillPaused(t, database, "after the migration", again != nil)
		})
	}
}
