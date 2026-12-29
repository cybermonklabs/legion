package integration_test

import (
	"context"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const walkFixture = `insert into projects (key, name, default_assignee) values ('REV', 'Revision', 'alice'), ('OTH', 'Other', 'alice');
	insert into project_rank_orders (project_key, rank_order) values ('REV', 'priority_first');
	insert into issues (key, project_key, number, title, created_by, rank, priority, status) values
	  ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'b', null, 'todo'),
	  ('REV-2', 'REV', 2, 'other candidate', '{"kind":"user","id":"alice"}', 'c', 2, 'todo'),
	  ('REV-3', 'REV', 3, 'parent', '{"kind":"user","id":"alice"}', 'd', 1, 'todo'),
	  ('REV-4', 'REV', 4, 'another parent', '{"kind":"user","id":"alice"}', 'e', 3, 'todo'),
	  ('REV-5', 'REV', 5, 'dependent lender', '{"kind":"user","id":"alice"}', 'a5', 0, 'todo'),
	  ('OTH-1', 'OTH', 1, 'dependent elsewhere', '{"kind":"user","id":"alice"}', 'a', 0, 'todo');
	update issues set parent_key = 'REV-3' where key = 'REV-1';
	insert into issue_links (issue_key, kind, target_key) values ('REV-5', 'blocked_by', 'REV-2')`

func seedWalk(t *testing.T, db *store.Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), walkFixture); err != nil {
		t.Fatalf("seed rank fixture: %v", err)
	}
}

func walkRankColumns(t *testing.T, db *store.Store) {
	seedWalk(t, db)
	ctx := t.Context()
	where := map[string]string{"issues": "key = 'REV-1'", "projects": "key = 'REV'", "project_rank_orders": "project_key = 'REV'"}
	owner := map[string]string{"issues": "issue REV-1", "projects": "project REV", "project_rank_orders": "project REV"}
	type change struct{ set, where, owner string }
	claim := change{set: `claimed_by = '{"kind":"user","id":"bob"}', claimed_at = now()`}
	tasks := change{set: "tasks_done = 1, tasks_total = 2, tasks_version = 1"}
	changes := map[string]change{
		"issues.parent_key": {set: "parent_key = 'REV-4'"}, "issues.priority": {set: "priority = 0"}, "issues.rank": {set: "rank = 'a0'"},
		"issues.status": {set: "status = 'done'", where: "key = 'REV-2'", owner: "issue REV-2"},
		"issues.number": {set: "number = 1000"}, "issues.created_by": {set: `created_by = '{"kind":"user","id":"bob"}'`},
		"issues.search":     {set: "search = to_tsvector('simple', 'walk')"},
		"issues.claimed_by": claim, "issues.claimed_at": claim,
		"issues.tasks_done": tasks, "issues.tasks_total": tasks, "issues.tasks_version": tasks,
		"projects.visibility": {set: "visibility = 'private'"}, "projects.gated_steps": {set: "gated_steps = array['spec']"},
		"projects.slack_channels":        {set: "slack_channels = array['C0ABCDEF1']"},
		"project_rank_orders.rank_order": {set: "rank_order = 'board_rank_alone'"},
	}
	unchangeable := map[string]string{
		"issues.key":                      "the issue's identity; a new key is another issue",
		"issues.project_key":              "moving an issue between projects is not a write Dispatch makes",
		"issues.created_at":               "the issue's create sets it, and no Dispatch write changes it",
		"projects.key":                    "the project's identity",
		"project_rank_orders.project_key": "the setting's identity",
	}
	read := func(tx pgx.Tx) (rankInputs, map[string]int64) {
		t.Helper()
		return readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
	}
	only := func(key string) []string { return []string{key} }
	moved := map[string]bool{}
	for _, column := range rankTableColumns(t, db) {
		name := column.table + "." + column.name
		if _, skip := unchangeable[name]; skip || column.generated {
			continue
		}
		chosen, found := changes[name]
		if !found {
			var value string
			value, found = changeOf(column)
			chosen = change{set: pgx.Identifier{column.name}.Sanitize() + " = " + value}
		}
		if !found {
			t.Errorf("the walk has no change for %s of type %s: give it one, or a reason it cannot change", name, column.kind)
			continue
		}
		if chosen.where == "" {
			chosen.where, chosen.owner = where[column.table], owner[column.table]
		}
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, "update "+column.table+" set "+chosen.set+" where "+chosen.where); err != nil {
				t.Errorf("change %s: %v", name, err)
				return
			}
			after, afterRevisions := read(tx)
			if reflect.DeepEqual(before, after) {
				advanced := advancedKeys(beforeRevisions, afterRevisions)
				if _, kept := keptRevisionInputs[name]; kept {
					if !slices.Equal(advanced, only(chosen.owner)) {
						t.Errorf("a change of %s, which the release before the one board order ranks by, advanced the revisions of %v; want the revision of %s alone",
							name, advanced, chosen.owner)
					}
					return
				}
				if len(advanced) != 0 {
					t.Errorf("a change of %s moved none of the load's inputs and advanced the revisions of %v", name, advanced)
				}
				return
			}
			moved[name] = true
			if advanced := advancedKeys(beforeRevisions, afterRevisions); !slices.Equal(advanced, only(chosen.owner)) {
				t.Errorf("a change of %s moved the load's inputs and advanced the revisions of %v; want the revision of %s alone",
					name, advanced, chosen.owner)
			}
		}()
	}
	for _, name := range []string{"issues.rank", "issues.status", "projects.visibility"} {
		if !moved[name] {
			t.Errorf("the walk did not see %s move the load's inputs", name)
		}
	}
	for _, link := range []struct{ dependent, blocker string }{{"REV-1", "REV-4"}, {"OTH-1", "REV-1"}} {
		name := link.dependent + " blocked_by " + link.blocker
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, link.dependent, link.blocker); err != nil {
				t.Fatalf("add %s: %v", name, err)
			}
			added, addedRevisions := read(tx)
			dependent := "issue " + link.dependent
			if advanced := advancedKeys(beforeRevisions, addedRevisions); reflect.DeepEqual(before, added) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("adding %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(before, added), advanced, dependent)
			}
			if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2`, link.dependent, link.blocker); err != nil {
				t.Fatalf("remove %s: %v", name, err)
			}
			removed, removedRevisions := read(tx)
			if advanced := advancedKeys(addedRevisions, removedRevisions); reflect.DeepEqual(added, removed) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("removing %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(added, removed), advanced, dependent)
			}
		}()
	}
}

func walkStatuses(t *testing.T, db *store.Store) {
	seedWalk(t, db)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ('REV-5', 'blocked_by', 'REV-1')`); err != nil {
		t.Fatalf("give REV-1 and REV-2 the same effective rank: %v", err)
	}
	starting := []string{"REV-1", "REV-2", "REV-4"}
	activeFirst := []string{"REV-2", "REV-1", "REV-4"}
	before, beforeRevisions := readRankInputs(t, tx, "REV", starting)
	if len(before.answer.Bands) != 1 || !slices.Equal(before.answer.Bands[0].Starting, starting) {
		t.Fatalf("both in todo: bands %v, want starting order %v", before.answer.Bands, starting)
	}
	for _, step := range []struct {
		status string
		moves  bool
		order  []string
	}{
		{"in_progress", true, activeFirst},
		{"needs_review", false, activeFirst},
		{"todo", true, starting},
		{"in_progress", true, activeFirst},
		{"done", true, starting},
		{"todo", true, starting},
	} {
		if _, err := tx.Exec(ctx, `update issues set status = $1 where key = 'REV-2'`, step.status); err != nil {
			t.Fatalf("set REV-2 %s: %v", step.status, err)
		}
		after, afterRevisions := readRankInputs(t, tx, "REV", starting)
		if len(after.answer.Bands) != 1 || !slices.Equal(after.answer.Bands[0].Starting, step.order) {
			t.Errorf("REV-2 to %s: bands %v, want starting order %v", step.status, after.answer.Bands, step.order)
		}
		moved, advanced := !reflect.DeepEqual(before, after), advancedKeys(beforeRevisions, afterRevisions)
		if step.moves && (!moved || !slices.Equal(advanced, []string{"issue REV-2"})) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want both, the revision of issue REV-2 alone",
				step.status, moved, advanced)
		}
		if !step.moves && (moved || len(advanced) != 0) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want neither", step.status, moved, advanced)
		}
		before, beforeRevisions = after, afterRevisions
	}
}

type rankInputs struct {
	answer deliveryrank.Answer
	ranks  deliveryrank.Each
}

func readRankInputs(t *testing.T, tx pgx.Tx, project string, starting []string) (rankInputs, map[string]int64) {
	t.Helper()
	ctx := t.Context()
	var projects []string
	if err := tx.QueryRow(ctx, `select array_agg(key) from projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	loaded, err := deliveryrank.Load(ctx, tx, project, nil, starting, nil, deliveryrank.ReadableBy(projects))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	inputs := rankInputs{answer: deliveryrank.BuildAnswer(project, nil, starting, nil, nil, loaded)}
	inputs.answer.ReadSet, inputs.answer.Revisions = deliveryrank.ReadSet{}, nil
	inputs.ranks, err = deliveryrank.LoadEach(ctx, tx, starting, func(string, bool) bool { return true })
	if err != nil {
		t.Fatalf("load each: %v", err)
	}
	revisions := map[string]int64{}
	rows, err := tx.Query(ctx, `select 'issue ' || issue_key, revision from delivery_rank_issue_revisions
		union all select 'project ' || project_key, revision from delivery_rank_project_revisions`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		var revision int64
		if err := rows.Scan(&key, &revision); err != nil {
			t.Fatal(err)
		}
		revisions[key] = revision
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return inputs, revisions
}

func advancedKeys(before, after map[string]int64) []string {
	var advanced []string
	for key, revision := range after {
		if revision > before[key] {
			advanced = append(advanced, key)
		}
	}
	slices.Sort(advanced)
	return advanced
}

var keptRevisionInputs = map[string]struct{}{
	"issues.priority": {}, "issues.parent_key": {}, "project_rank_orders.rank_order": {},
}

type rankTableColumn struct {
	table, name, kind string
	generated         bool
}

func rankTableColumns(t *testing.T, db *store.Store) []rankTableColumn {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select table_name, column_name, udt_name, is_generated = 'ALWAYS'
		from information_schema.columns
		where table_schema = current_schema() and table_name in ('issues', 'projects', 'project_rank_orders')
		order by table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankTableColumn, error) {
		var column rankTableColumn
		err := row.Scan(&column.table, &column.name, &column.kind, &column.generated)
		return column, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("information_schema named no column of the rank tables")
	}
	return columns
}

func changeOf(column rankTableColumn) (string, bool) {
	name := pgx.Identifier{column.name}.Sanitize()
	switch column.kind {
	case "text", "varchar", "bpchar":
		return "coalesce(" + name + ", '') || 'z'", true
	case "int2", "int4", "int8", "numeric":
		return "coalesce(" + name + ", 0) + 1", true
	case "bool":
		return "not coalesce(" + name + ", false)", true
	case "timestamptz", "timestamp":
		return "coalesce(" + name + ", now()) + interval '1 day'", true
	case "date":
		return "coalesce(" + name + ", current_date) + 1", true
	case "_text":
		return "array_append(coalesce(" + name + ", '{}'::text[]), 'walk')", true
	case "uuid":
		return "gen_random_uuid()", true
	}
	return "", false
}
