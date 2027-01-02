//go:build testhooks

package store

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func joinedBefore(t *testing.T) int {
	t.Helper()
	joined, err := strconv.Atoi(joinedRowSecurity[:len(migrationVersion)])
	if err != nil {
		t.Fatal(err)
	}
	return migrationBefore(t, joined)
}

func suggestANodeOfAnotherProject(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	plant(t, database, "graph_nodes", map[string]any{"kind": "lens_kind", "id": "fill-kind", "project_key": "SEEDB", "visibility": "project", "state": "current"})
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'KEYCASE-1', 'user', 'carol', 'related', 1, 'lens_kind', 'fill-kind')`)
	changeRow(t, database, `insert into issue_facts (project_key, issue_key, root_key) values ('SEEDA', 'KEYCASE-1', 'KEYCASE-2')`)
	changeRow(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key) values ('SEEDA', 'KEYCASE-1', now(), 'implementer', 'KEYCASE-2', 'out_of_tree', 'KEYCASE-2')`)
}

func nameAnIssueBeforeItIsThere(t *testing.T, database *Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into issue_facts (project_key, issue_key, root_key) values ('SEEDA', 'KEYCASE-9', 'KEYCASE-2')`,
		`insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key) values ('SEEDA', 'KEYCASE-9', now(), 'implementer', 'KEYCASE-2', 'out_of_tree', 'KEYCASE-2')`,
		`insert into issue_sessions (issue_key, session_id, first_at) values ('KEYCASE-9', 'session-9', now())`,
		`insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('KEYCASE-9', 1, 'KEYCASE-9 first')`,
		`insert into question_owner_revisions (issue_key, weight) values ('KEYCASE-9', 1)`,
		`insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-9', 'SEEDA', 9, 'comes after its rows', '00000000000000000009', '{"kind":"user","id":"carol"}')`,
	} {
		changeRow(t, database, statement)
	}
}

// TestTheKeyFillBeginsAgainWhereItsRowsFollowOthers: the release before stamps a suggestion without the graph node that it
// names, and leaves a row that came before its issue as it is when the issue comes. Its walk over such a table can have ended, so
// nothing else would give that row its keys. A fill that stands at an earlier table pauses too, and goes on from there. A server
// that drops the message tables lifts a pause by its reason once they are gone, and it can be older than these rules, so the
// pause keeps neither of the two reasons that it knows. Each other reason stays.
func TestTheKeyFillBeginsAgainWhereItsRowsFollowOthers(t *testing.T) {
	t.Parallel()
	before := joinedBefore(t)
	for _, test := range []struct {
		name         string
		begun, ended []string
		again        []string
		paused       bool
		stop, stays  string
	}{
		{name: "the walks have ended", ended: judgedAnewHere, again: judgedAnewHere, paused: true},
		{name: "the fill stands at a table before them", begun: []string{"comments"}, paused: true},
		{name: "no fill has begun"},
		{name: "the fill waits for the message tables", begun: []string{"comments"}, paused: true,
			stop: "The key fill ran until 20270102060000_messages_left stopped it. It goes on by itself once the message tables are gone."},
		{name: "an older server stopped the fill at a table that is gone", begun: []string{"comments"}, paused: true,
			stop: `the key fill cannot run its step comments: SQLSTATE 42P01: relation "public.messages" does not exist`},
		{name: "the fill refused its own write", begun: []string{"comments"}, paused: true,
			stop: "the trigger planted wrote comments", stays: "the trigger planted wrote comments"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, before)
			suggestANodeOfAnotherProject(t, database)
			nameAnIssueBeforeItIsThere(t, database)
			setKeyFillSteps(t, database, test.begun, 9, test.ended)
			changeRow(t, database, `update key_fills set next_block = 9 where started_at is not null`)
			changeRow(t, database, unpauseKeyFill)
			if test.stop != "" {
				changeRow(t, database, `update key_fill_control set paused = true, stopped_because = $1`, test.stop)
			}
			migrateAbove(t, database, before, math.MaxInt)

			if again := readNames(t, database.Pool, `select table_name from key_fills where started_at is not null and done_at is null and next_block = 0 order by table_name`); !slices.Equal(again, test.again) {
				t.Errorf("the steps %v begin again, want %v", again, test.again)
			}
			if kept := readNames(t, database.Pool, `select table_name from key_fills where done_at is null and next_block = 9 order by table_name`); !slices.Equal(kept, test.begun) {
				t.Errorf("the steps %v go on where they stood, want %v", kept, test.begun)
			}
			requireKeyFillPaused(t, database, "after the migration", test.paused)
			contentWant(t, database, `select coalesce(stopped_because, '') from key_fill_control`, test.stays)
			if test.again == nil {
				return
			}
			for _, table := range judgedAnewHere {
				if stale, err := database.MisKeyedRowsForTest(t.Context(), table); err != nil || len(stale) == 0 {
					t.Errorf("before the walk the rows of %s have the keys of what they name already: %v (%v)", table, stale, err)
				}
			}
			changeRow(t, database, unpauseKeyFill)
			fillClock(t, database)
			if err := database.FillKeys(testwait.Context(t), discardLog); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityExpectedKeys(t, database, append([]string{"graph_nodes"}, judgedAnewHere...))
		})
	}
}

// TestTheFillMovesTheKeysOfMessagesCommentsAndQuestionsWithTheirNodes: a step that changes the keys of such a row also
// changes its graph node's, through the trigger. The control does not count the nodes among what the step may change.
func TestTheFillMovesTheKeysOfMessagesCommentsAndQuestionsWithTheirNodes(t *testing.T) {
	t.Parallel()
	posts := map[string]string{"messages": "message", "comments": "comment", "asks": "ask"}
	withoutNodes := maps.Clone(RowSecurityClasses)
	nodes := withoutNodes["graph_nodes"]
	nodes.Activated = false
	withoutNodes["graph_nodes"] = nodes
	for table, kind := range posts {
		for name, classes := range map[string]RowSecurityList{"the nodes count": RowSecurityClasses, "control: the nodes do not count": withoutNodes} {
			t.Run(table+"/"+name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				fillClock(t, database)
				seedContentProjects(t, database)
				const id = "9d000000-0000-4000-8000-000000000021"
				plant(t, database, table, map[string]any{"id": id, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}})
				plant(t, database, "graph_nodes", map[string]any{"kind": kind, "id": id, "visibility": "project", "state": "live", "made_by": map[string]any{"kind": "user", "id": "carol"}})
				stepsOver := func(classes RowSecurityList, tables ...string) []keyFill {
					return slices.DeleteFunc(classes.keyFills(), func(step keyFill) bool { return !slices.Contains(tables, step.table) })
				}
				if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, stepsOver(RowSecurityClasses, table, "graph_nodes")); err != nil {
					t.Fatal(err)
				}
				requireRowSecurityExpectedKeys(t, database, []string{table, "graph_nodes"})
				projects := func() []string {
					t.Helper()
					return readNames(t, database.Pool, `select distinct subject_project from graph_nodes where id = '`+id+`'`)
				}
				if held := projects(); !slices.Equal(held, []string{"SEEDA"}) {
					t.Fatalf("before the move the node of the %s is in %v, want the project of its issue", kind, held)
				}
				steps := stepsOver(classes, table)
				var again []string
				for _, step := range steps {
					again = append(again, cmp.Or(step.progress, step.table))
				}
				storedByAnEarlierRelease(t, database, `update `+table+` set issue_key = 'KEYCASE-2', project_key = null where id = '`+id+`';
					delete from key_fills where table_name in (`+QuoteLiterals(again)+`)`)

				err := database.fillKeys(testwait.Context(t), discardLog, classes, steps)
				if name != "the nodes count" {
					if !errors.Is(err, ErrKeyFillStrayed) {
						t.Errorf("a step that may not change a node ends with %v, want it stopped", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("the steps over %s: %v", table, err)
				}
				for _, step := range steps {
					if record := readKeyFill(t, database, cmp.Or(step.progress, step.table)); !record.done {
						t.Errorf("the step %s over %s records %+v, want it done", step.progress, table, record)
					}
				}
				requireKeyFillPaused(t, database, "after the steps", false)
				if held := projects(); !slices.Equal(held, []string{"SEEDB"}) {
					t.Errorf("after the steps the node of the %s is in %v, want the project that the %s moved to", kind, held, kind)
				}
				requireRowSecurityExpectedKeys(t, database, []string{table, "graph_nodes"})
			})
		}
	}
}
