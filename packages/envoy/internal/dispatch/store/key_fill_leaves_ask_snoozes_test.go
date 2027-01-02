//go:build testhooks

package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	askSnoozes           = "user_ask_snooze"
	marksMoveVersion     = 20270102061500
	marksMovedVersion    = 20270102061502
	snoozesLeftVersion   = 20270102061503
	snoozedQuestion      = "a0000000-0000-4000-8000-0000000000aa"
	snoozedQuestionPaper = "d0000000-0000-4000-8000-0000000000aa"
)

func seedMarksToFill(t *testing.T, db *Store) {
	t.Helper()
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('SNZ', 'Snoozes', 'alice'), ('SNE', 'Elsewhere', 'alice')`)
	changeRow(t, db, `insert into issues (key, project_key, number, title, created_by, rank) values ('SNZ-1', 'SNZ', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
	changeRow(t, db, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'SNZ', 'paper', 'paper.md', 'doc', '{"kind":"user","id":"alice"}')`, snoozedQuestionPaper)
	changeRow(t, db, `insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"session","id":"s1"}', 'Whose?')`, snoozedQuestion, snoozedQuestionPaper)
	changeRow(t, db, `insert into comments (artifact_id, ask_id, author, body) values ($2, $1, '{"kind":"user","id":"bob"}', 'Mine?')`, snoozedQuestion, snoozedQuestionPaper)
	changeRow(t, db, `insert into user_ask_snooze (login, ask_id, snoozed_until) values ('bob', $1, now() + interval '1 day')`, snoozedQuestion)
	changeRow(t, db, `insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq) values ('bob', 'SNZ-1', true, 1, '["pinned_items:comment:y"]', 1)`)
}

func TestAQuestionMovesAndTheKeyFillEndsWithNoTableOfSnoozes(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedMarksToFill(t, db)
	changeRow(t, db, `alter table user_ask_snooze rename to user_ask_snooze_gone`)
	for what, statement := range map[string]string{
		"moves":    `update artifacts set project_key = 'SNE' where id = $1`,
		"is saved": `update asks set question = 'Whose now?' where artifact_id = $1`,
	} {
		if _, err := db.Pool.Exec(t.Context(), statement, snoozedQuestionPaper); err != nil {
			t.Errorf("the question %s: %v", what, err)
		}
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update asks set project_key = null`)
	}); err != nil {
		t.Fatal(err)
	}
	fillRowSecurityKeys(t, db)
	if project := readText(t, db, `select project_key from asks`); project != "SNE" {
		t.Errorf("after the move and the key fill the question's project is %s, want SNE", project)
	}
}

func TestOnlyItsOwnTriggersNameAskSnoozes(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	rows, err := db.Pool.Query(t.Context(), `select p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public' and position('user_ask_snooze' in p.proname || p.prosrc || pg_get_function_arguments(p.oid)) <> 0 order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"user_ask_snooze_moves_to_threads", "user_ask_snooze_row_security_stamp", "user_threads_snooze_states_old"}; !slices.Equal(named, want) {
		t.Errorf("the functions that name %s are %v, want %v", askSnoozes, named, want)
	}
}

// TestTheFillOfTheReleaseBeforeEndsPastTheMarks moves the marks while the key fill of the release before is about to begin
// its first batch on their tables. It walks the snoozes too until the last migration ends their step.
func TestTheFillOfTheReleaseBeforeEndsPastTheMarks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		through int
		snoozes string
	}{
		"with the step of the snoozes open":  {marksMovedVersion, "SNZ"},
		"with the step of the snoozes ended": {snoozesLeftVersion, "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fillOfTheReleaseBeforeEndsPastTheMarks(t, test.through, test.snoozes)
		})
	}
}

func fillOfTheReleaseBeforeEndsPastTheMarks(t *testing.T, through int, snoozes string) {
	t.Helper()
	ctx := testwait.Context(t)
	before := migrationBefore(t, marksMoveVersion)
	db := openMigratedTestStore(t, before)
	seedMarksToFill(t, db)
	keyOf := map[string]string{askSnoozes: "project_key", "user_issue_state": "project_key", "user_threads": "subject_project"}
	tables := slices.Sorted(maps.Keys(keyOf))
	requireKeys := func(when, others, snoozes string) {
		t.Helper()
		for table, key := range keyOf {
			want := others
			if table == askSnoozes {
				want = snoozes
			}
			if held := readText(t, db, `select coalesce(string_agg(distinct coalesce(`+key+`, 'none'), ' '), 'no row') from `+table); held != want {
				t.Errorf("%s the rows of %s hold the project %s, want %s", when, table, held, want)
			}
		}
	}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var statements []string
		for _, table := range tables {
			statements = append(statements, `update `+table+` set `+keyOf[table]+` = null`)
		}
		return inReplicaRole(ctx, tx, statements...)
	}); err != nil {
		t.Fatal(err)
	}
	requireKeys("before the fill", "none", "none")
	earlier := cloneRowSecurityClasses(RowSecurityClasses)
	table := earlier[askSnoozes]
	table.Leaving = ""
	earlier[askSnoozes] = table
	fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) })
	if len(fills) != len(tables) {
		t.Fatalf("the key fill of the release before has %d steps for %s, want %d", len(fills), strings.Join(tables, ", "), len(tables))
	}
	fill := holdKeyFillOf(t, db, earlier, fills)
	if err := db.MigrateThrough(context.WithoutCancel(ctx), through); err != nil {
		t.Fatal(err)
	}
	if ended := readKeyFill(t, db, askSnoozes).done; ended != (through == snoozesLeftVersion) {
		t.Errorf("after migration %d the step of %s has ended: %t", through, askSnoozes, ended)
	}
	fill.release()
	if err := testwait.Receive(t, "the key fill of the release before", fill.ended); err != nil {
		t.Errorf("the key fill of the release before ends with %v", err)
	}
	if stopped := readText(t, db, `select coalesce((select stopped_because from key_fill_control), '')`); stopped != "" {
		t.Errorf("the key fill stopped because %s", stopped)
	}
	requireKeys("after the fill", "SNZ", snoozes)
	if left := readText(t, db, `select coalesce(string_agg(table_name, ' '), '') from key_fills
		where done_at is null and table_name in ('user_ask_snooze', 'user_issue_state', 'user_threads')`); left != "" {
		t.Errorf("after the fill these steps are open: %s", left)
	}
}
